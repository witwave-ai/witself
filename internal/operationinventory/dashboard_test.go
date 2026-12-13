package operationinventory

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	gotoken "go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/routeinventory"
)

const (
	dashboardHTTP   Surface = "dashboard HTTP"
	dashboardReader Surface = "dashboard Reader"
	dashboardClass          = "testdata/dashboard.classes"
	dashboardDir            = "internal/dashboard"
	registerFile            = dashboardDir + "/dashboard.go"
	accountFile             = dashboardDir + "/account.go"
	readerFile              = dashboardDir + "/reader.go"
	bodyFile                = dashboardDir + "/message_body.go"
	accountLoop             = "mux.Handle(\"GET \"+path, secure(cfg, session, accountHandler(accounts, resource)))"
)

type sourceTree struct {
	*gotoken.FileSet
	root, file, old, replacement string
	t                            *testing.T
	siteNodes                    map[string][]ast.Node
	parsedBytes                  map[*gotoken.File][]byte
}

func newSourceTree(t *testing.T) sourceTree {
	root, err := routeinventory.RepoRoot()
	mustCensus(t, err)
	return sourceTree{FileSet: gotoken.NewFileSet(), root: root, t: t}
}
func censusBytes(t *testing.T, root, file string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	mustCensus(t, err)
	return data
}
func mustCensus(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func (s sourceTree) sourceBytes(file string) []byte {
	data := censusBytes(s.t, s.root, file)
	if file == s.file {
		text := strings.Join(fixtureLines(data), "\n")
		prefix, suffix := splitSource(s.t, file, text, s.old)
		data = []byte(prefix + s.replacement + suffix)
	}
	return data
}
func (s sourceTree) read(file string) *ast.File {
	data := s.sourceBytes(file)
	tree, err := parser.ParseFile(s.FileSet, file, data, parser.SkipObjectResolution)
	mustCensus(s.t, err)
	if s.parsedBytes != nil {
		s.parsedBytes[s.File(tree.Pos())] = data
	}
	return tree
}
func (s sourceTree) cite(n ast.Node) Site {
	p := s.PositionFor(n.Pos(), false)
	return Site{p.Filename, p.Line}
}
func (s Site) String() string { return fmt.Sprintf("%s:%d", s.File, s.Line) }
func (s sourceTree) line(file, text string) Site {
	data := strings.Join(fixtureLines(censusBytes(s.t, s.root, file)), "\n")
	prefix, _ := splitSource(s.t, file, data, text)
	return Site{file, strings.Count(prefix, "\n") + 1}
}
func splitSource(t *testing.T, file, text, part string) (string, string) {
	t.Helper()
	before, after, found := strings.Cut(text, part)
	if !found || strings.Contains(after, part) {
		t.Fatalf("source edit must match once in %s", file)
	}
	return before, after
}
func descendants[T ast.Node](root ast.Node) []T {
	var result []T
	for node := range ast.Preorder(root) {
		if matching, ok := node.(T); ok {
			result = append(result, matching)
		}
	}
	return result
}
func (s sourceTree) function(file, name string) *ast.FuncDecl {
	for _, fn := range descendants[*ast.FuncDecl](s.read(file)) {
		if fn.Name.Name == name {
			return fn
		}
	}
	s.t.Fatalf("missing %s declaration in %s", name, file)
	return nil
}
func spelling(e ast.Expr) string         { return types.ExprString(e) }
func literal(e ast.Expr) (string, error) { return strconv.Unquote(spelling(e)) }
func methodName(e ast.Expr) string {
	return strings.ToUpper(strings.TrimPrefix(spelling(e), "http.Method"))
}

type evidence map[string]Site

func claim(seen evidence, surface Surface, key string, at Site) error {
	if first, exists := seen[key]; exists {
		return fatal("ambiguous", "ambiguous %s %q at %s\nfirst declared at %s", surface, key, at, first)
	}
	seen[key] = at
	return nil
}
func difference(kind, label string, want, have evidence) error {
	for _, side := range []struct {
		expected, actual evidence
		direction        string
	}{{want, have, "missing"}, {have, want, "unexpected"}} {
		for _, key := range slices.Sorted(maps.Keys(side.expected)) {
			if _, ok := side.actual[key]; !ok {
				return fatal(kind, "%s %s %q at %s", label, side.direction, key, side.expected[key])
			}
		}
	}
	return nil
}

type routeEvidence struct {
	sites    []Site
	handler  string
	resource string
}
type dashboardView map[string]routeEvidence

var dashboardPattern = regexp.MustCompile(`^[^/\s]+ /[^\s]*$`)

func dashboardKey(pattern string, at Site) (string, error) {
	switch {
	case strings.HasPrefix(pattern, "/"):
		pattern = "ANY " + pattern
	case strings.HasPrefix(pattern, "ANY "):
		return "", fatal("reserved method", "%s route declares the reserved method %q at %s", dashboardHTTP, "ANY", at)
	}
	if !dashboardPattern.MatchString(pattern) {
		return "", fatal("route shape", "%s malformed pattern %q at %s", dashboardHTTP, pattern, at)
	}
	return pattern, nil
}
func (s sourceTree) files(dir string) []*ast.File {
	files, err := filepath.Glob(filepath.Join(s.root, dir, "*.go"))
	mustCensus(s.t, err)
	var parsed []*ast.File
	for _, file := range files {
		name := filepath.Base(file)
		if !strings.HasSuffix(name, "_test.go") {
			parsed = append(parsed, s.read(dir+"/"+name))
		}
	}
	return parsed
}

func (s sourceTree) functions(dir string) []*ast.FuncDecl {
	var functions []*ast.FuncDecl
	for _, file := range s.files(dir) {
		functions = append(functions, descendants[*ast.FuncDecl](file)...)
	}
	return functions
}

type accountPath struct {
	resource, path string
	at             Site
	node           *ast.KeyValueExpr
}

func (s sourceTree) accountPaths() ([]accountPath, error) {
	// The guards report malformed declarations before indexing or asserting AST nodes.
	// Removing a guard can cause a panic, which supplies no refusal evidence.
	file := s.read(accountFile)
	var specs []*ast.ValueSpec
	for _, decl := range file.Decls {
		if group, ok := decl.(*ast.GenDecl); ok && group.Tok == gotoken.VAR {
			for _, spec := range group.Specs {
				specs = append(specs, spec.(*ast.ValueSpec))
			}
		}
	}
	for _, spec := range specs {
		if spec.Names[0].Name != "accountPaths" {
			continue
		}
		if len(spec.Values) != 1 {
			return nil, fatal("route shape", "dashboard handler expansion not recognized at %s", s.cite(spec))
		}
		list, ok := spec.Values[0].(*ast.CompositeLit)
		if !ok || spelling(list.Type) != "map[Resource]string" {
			return nil, fatal("route shape", "dashboard handler expansion not recognized at %s", s.cite(spec))
		}
		var paths []accountPath
		seen := evidence{}
		for _, entry := range list.Elts {
			item, ok := entry.(*ast.KeyValueExpr)
			if !ok {
				return nil, fatal("route shape", "dashboard handler expansion not recognized at %s", s.cite(entry))
			}
			resource, at := spelling(item.Key), s.cite(item)
			path, err := literal(item.Value)
			if err != nil {
				return nil, fatal("route shape", "dashboard handler expansion not recognized for %s at %s", resource, at)
			}
			if err := claim(seen, dashboardHTTP, resource, at); err != nil {
				return nil, err
			}
			paths = append(paths, accountPath{resource, path, at, item})
		}
		return paths, nil
	}
	return nil, fatal("route shape", "dashboard handler expansion not recognized at %s", s.cite(file))
}

// Runtime writes to the declared map are outside this static check.
func (s sourceTree) registerAccountShadow(fn *ast.FuncDecl) error {
	for node := range ast.Preorder(fn) {
		var names []*ast.Ident
		var signature *ast.FuncType
		switch decl := node.(type) {
		case *ast.ValueSpec:
			names = decl.Names
		case *ast.FuncDecl:
			signature = decl.Type
		case *ast.FuncLit:
			signature = decl.Type
		case *ast.AssignStmt:
			if decl.Tok == gotoken.DEFINE {
				names = declaredIdentifiers(decl.Lhs)
			}
		case *ast.RangeStmt:
			if decl.Tok == gotoken.DEFINE {
				names = declaredIdentifiers([]ast.Expr{decl.Key, decl.Value})
			}
		}
		if signature != nil {
			for _, fields := range []*ast.FieldList{signature.Params, signature.Results} {
				if fields != nil {
					for _, field := range fields.List {
						names = append(names, field.Names...)
					}
				}
			}
		}
		for _, name := range names {
			if name.Name == "accountPaths" {
				return fatal("unsupported shadow", "dashboard registration has unsupported shadow of accountPaths at %s", s.cite(name))
			}
		}
	}
	return nil
}

func declaredIdentifiers(expressions []ast.Expr) []*ast.Ident {
	var names []*ast.Ident
	for _, expr := range expressions {
		if name, ok := expr.(*ast.Ident); ok {
			names = append(names, name)
		}
	}
	return names
}
func (view dashboardView) add(pattern, handler string, sites ...Site) (string, error) {
	key, err := dashboardKey(pattern, sites[0])
	if err != nil {
		return "", err
	}
	if first, ok := view[key]; ok {
		return "", fatal("ambiguous", "ambiguous %s %q at %s\nfirst declared at %s", dashboardHTTP, key, sites[0], first.sites[0])
	}
	view[key] = routeEvidence{sites: sites, handler: handler}
	return key, nil
}
func (s sourceTree) dashboardRoutes(view dashboardView) error {
	for _, file := range s.files(dashboardDir) {
		var register *ast.FuncDecl
		direct := make(map[*ast.CallExpr]bool)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "Register" && fn.Body != nil {
				register = fn
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if _, nested := node.(*ast.FuncLit); nested {
						return false
					}
					if call, ok := node.(*ast.CallExpr); ok {
						direct[call] = true
					}
					return true
				})
			}
		}
		for _, call := range descendants[*ast.CallExpr](file) {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
				continue
			}
			at := s.cite(call)
			if at.File != registerFile || !direct[call] || spelling(sel.X) != "mux" || len(call.Args) != 2 {
				return fatal("registration site", "unexpected %s registration at %s", dashboardHTTP, at)
			}
			pattern, err := literal(call.Args[0])
			if err == nil {
				key, err := view.add(pattern, handlerName(call.Args[1]), at)
				if err != nil {
					return err
				}
				s.recordSites(key, call)
				continue
			}
			if err := s.expandAccountRoutes(view, register, call); err != nil {
				return err
			}
		}
	}
	return nil
}
func sourceForm(n ast.Node) string {
	var out bytes.Buffer
	_ = format.Node(&out, gotoken.NewFileSet(), n)
	return out.String()
}

func (s sourceTree) expandAccountRoutes(view dashboardView, fn *ast.FuncDecl, call *ast.CallExpr) error {
	at := s.cite(call)
	for _, loop := range descendants[*ast.RangeStmt](fn) {
		if !slices.Contains(descendants[*ast.CallExpr](loop), call) {
			continue
		}
		if err := s.registerAccountShadow(fn); err != nil {
			return err
		}
		if sourceForm(loop) != "for resource, path := range accountPaths {\n\tif resource == ResourceAccountSupportTicket {\n\t\tpath += \"{id}\"\n\t}\n\tmux.Handle(\"GET \"+path, secure(cfg, session, accountHandler(accounts, resource)))\n}" {
			return fatal("route shape", "dashboard handler expansion not recognized at %s (registration at %s)", s.cite(loop), at)
		}
		guard := loop.Body.List[0].(*ast.IfStmt)
		resource := spelling(guard.Cond.(*ast.BinaryExpr).Y)
		suffix, _ := literal(guard.Body.List[0].(*ast.AssignStmt).Rhs[0])
		method, _ := literal(call.Args[0].(*ast.BinaryExpr).X)
		handler := handlerName(call.Args[1])
		paths, err := s.accountPaths()
		if err != nil {
			return err
		}
		for _, item := range paths {
			path := item.path
			if item.resource == resource {
				path += suffix
			}
			key := method + path
			if _, err := view.add(key, handler, at, item.at); err != nil {
				return err
			}
			view[key] = routeEvidence{sites: []Site{at, item.at}, handler: handler, resource: item.resource}
			s.recordSites(key, call, item.node)
		}
		return nil
	}
	return fatal("route shape", "dashboard handler expansion not recognized at %s", at)
}
func handlerName(expr ast.Expr) string {
	if call, ok := expr.(*ast.CallExpr); ok {
		switch spelling(call.Fun) {
		case "secure":
			return handlerName(call.Args[2])
		case "http.HandlerFunc":
			return spelling(call.Args[0])
		default:
			return spelling(call.Fun)
		}
	}
	return spelling(expr)
}

func (s sourceTree) dashboardMethods(view dashboardView) error {
	for _, rule := range []struct{ path, file, handler, expected string }{
		{"/api/prefs", registerFile, "prefsHandler", "GET PUT"},
		{"/api/messages/{id}/body", bodyFile, "messageBodyHandler", "GET"},
	} {
		fn := s.function(rule.file, rule.handler)
		registered, ok := view["ANY "+rule.path]
		if !ok {
			return fatal("method registration", "dashboard route %q needs a methodless registration for %s at %s", rule.path, rule.handler, s.cite(fn))
		}
		if registered.handler != rule.handler {
			return fatal("method registration", "dashboard route %q registers %s at %s; expected %s at %s",
				rule.path, registered.handler, registered.sites[0], rule.handler, s.cite(fn))
		}
		methods, err := s.requestMethods(fn)
		if err != nil {
			return err
		}
		want, have := evidence{}, evidence{}
		for _, method := range strings.Fields(rule.expected) {
			want[method] = s.cite(fn)
		}
		for method, node := range methods {
			have[method] = s.cite(node)
		}
		if err := difference("method coverage", "dashboard method coverage for "+rule.path, want, have); err != nil {
			return err
		}
		for _, method := range slices.Sorted(maps.Keys(have)) {
			key, err := view.add(method+" "+rule.path, registered.handler, have[method])
			if err != nil {
				return err
			}
			s.recordSites(key, methods[method])
		}
	}
	return nil
}

func methodConstant(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && spelling(ast.Unparen(sel.X)) == "http" && strings.HasPrefix(sel.Sel.Name, "Method")
}

func handlerLiteral(fn *ast.FuncDecl) *ast.FuncLit {
	if fn.Body != nil && len(fn.Body.List) == 1 {
		if ret, ok := fn.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			if ctor, ok := ret.Results[0].(*ast.CallExpr); ok && spelling(ctor.Fun) == "http.HandlerFunc" && len(ctor.Args) == 1 {
				handler, _ := ctor.Args[0].(*ast.FuncLit)
				return handler
			}
		}
	}
	return nil
}

func statementCall(stmt ast.Stmt) *ast.CallExpr {
	if expr, ok := stmt.(*ast.ExprStmt); ok {
		call, _ := expr.X.(*ast.CallExpr)
		return call
	}
	return nil
}

func stringLiteral(expr ast.Expr) bool {
	lit, ok := expr.(*ast.BasicLit)
	return ok && lit.Kind == gotoken.STRING
}

func methodRefusal(stmt ast.Stmt) bool {
	call := statementCall(stmt)
	return call != nil && spelling(call.Fun) == "writeJSONError" && len(call.Args) == 3 && !call.Ellipsis.IsValid() &&
		spelling(call.Args[0]) == "w" && spelling(call.Args[1]) == "http.StatusMethodNotAllowed" && stringLiteral(call.Args[2])
}

func refusesMethod(body []ast.Stmt) bool {
	if len(body) < 2 || sourceForm(body[len(body)-1]) != "return" {
		return false
	}
	return methodRefusal(body[len(body)-2])
}

func refusesSwitchMethod(body []ast.Stmt) bool {
	if len(body) == 0 || len(body) > 2 || !methodRefusal(body[len(body)-1]) {
		return false
	}
	if len(body) == 1 {
		return true
	}
	call := statementCall(body[0])
	if call == nil || spelling(call.Fun) != "w.Header().Set" || len(call.Args) != 2 || call.Ellipsis.IsValid() || spelling(call.Args[0]) != `"Allow"` {
		return false
	}
	return stringLiteral(call.Args[1])
}

func (s sourceTree) requestMethods(fn *ast.FuncDecl) (map[string]ast.Expr, error) {
	handler := handlerLiteral(fn)
	if handler == nil {
		return nil, fatal("method shape", "unrecognized dashboard handler constructor at %s", s.cite(fn))
	}
	methods := make(map[string]ast.Expr)
	accepted := make(map[ast.Expr]bool)
	var methodTest, unsupported ast.Stmt
	var fallback *ast.CaseClause
	defaultCount := 0
	add := func(expr ast.Expr) {
		accepted[expr] = true
		methods[methodName(expr)] = expr
	}
	for _, stmt := range handler.Body.List {
		switch stmt := stmt.(type) {
		case *ast.SwitchStmt:
			if stmt.Init == nil && spelling(stmt.Tag) == "r.Method" {
				accepted[stmt.Tag] = true
				for _, branch := range stmt.Body.List {
					clause := branch.(*ast.CaseClause)
					if len(clause.List) == 0 {
						fallback = clause
						defaultCount++
					}
					for _, method := range clause.List {
						if !methodConstant(method) {
							return nil, fatal("method shape", "unsupported dashboard method case %s at %s", spelling(method), s.cite(method))
						}
						add(method)
					}
				}
			}
		case *ast.IfStmt:
			cond, ok := stmt.Cond.(*ast.BinaryExpr)
			if !ok || stmt.Init != nil || stmt.Else != nil || cond.Op != gotoken.NEQ ||
				spelling(cond.X) != "r.Method" || !methodConstant(cond.Y) || !refusesMethod(stmt.Body.List) {
				continue
			}
			accepted[cond.X] = true
			add(cond.Y)
			for i, step := range stmt.Body.List[:len(stmt.Body.List)-2] {
				call := statementCall(step)
				if i != 0 || call == nil || spelling(call.Fun) != "w.Header().Set" || len(call.Args) != 2 || call.Ellipsis.IsValid() || spelling(call.Args[0]) != `"Allow"` {
					unsupported = step
					continue
				}
				// Literal Allow strings are outside the method census.
				if !methodConstant(call.Args[1]) {
					if !stringLiteral(call.Args[1]) {
						unsupported = step
					}
					continue
				}
				if spelling(call.Args[1]) != spelling(cond.Y) {
					return nil, fatal("method shape", "dashboard Allow uses %s; guard uses %s at %s",
						spelling(call.Args[1]), spelling(cond.Y), s.cite(call.Args[1]))
				}
				accepted[call.Args[1]] = true
			}
		}
		if len(accepted) != 0 {
			methodTest = stmt
			break
		}
	}
	for _, sel := range descendants[*ast.SelectorExpr](fn) {
		if (sel.Sel.Name == "Method" || methodConstant(sel)) && !accepted[sel] {
			return nil, fatal("method shape", "unsupported dashboard method use %s at %s", spelling(sel), s.cite(sel))
		}
	}
	if unsupported != nil {
		return nil, fatal("method shape", "unsupported dashboard method refusal at %s", s.cite(unsupported))
	}
	if methodTest != nil && handler.Body.List[0] != methodTest {
		return nil, fatal("method shape", "unsupported dashboard method prefix at %s", s.cite(handler.Body.List[0]))
	}
	if stmt, ok := methodTest.(*ast.SwitchStmt); ok {
		if handler.Body.List[len(handler.Body.List)-1] != stmt || defaultCount != 1 ||
			fallback != nil && !refusesSwitchMethod(fallback.Body) {
			return nil, fatal("method shape", "unsupported dashboard method refusal at %s", s.cite(stmt))
		}
	}
	return methods, nil
}

func (s sourceTree) dashboardResources() ([]Operation, error) {
	declared, bound := evidence{}, evidence{}
	declarations, labels := make(map[string]ast.Node), make(map[string]ast.Node)
	for _, group := range descendants[*ast.GenDecl](s.read(readerFile)) {
		if group.Tok != gotoken.CONST {
			continue
		}
		resource := false
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			if value.Type != nil || len(value.Values) != 0 {
				resource = spelling(value.Type) == "Resource"
			}
			if resource {
				for _, id := range value.Names {
					declared[id.Name] = s.cite(id)
					declarations[id.Name] = id
				}
			}
		}
	}
	for _, stmt := range descendants[*ast.SwitchStmt](s.function(readerFile, "Read")) {
		if spelling(stmt.Tag) == "in.Resource" {
			for _, branch := range stmt.Body.List {
				for _, id := range branch.(*ast.CaseClause).List {
					if err := claim(bound, dashboardReader, spelling(id), s.cite(id)); err != nil {
						return nil, err
					}
					labels[spelling(id)] = id
				}
			}
		}
	}
	if err := difference("read binding", "dashboard Reader binding", declared, bound); err != nil {
		return nil, err
	}
	var ops []Operation
	for _, key := range slices.Sorted(maps.Keys(declared)) {
		ops = append(ops, Operation{key, []Site{declared[key], bound[key]}})
		s.recordSites(key, declarations[key], labels[key])
	}
	return ops, nil
}

func (s sourceTree) readerTransport(routes dashboardView, keys map[string]string) ([]Operation, error) {
	match := func(key string, handler ast.Expr, at Site) error {
		name := handlerName(handler)
		if routes[key].handler != name {
			return fatal("transport mapping", "dashboard Reader %q has no matching %s registration at %s", key, name, at)
		}
		return nil
	}
	var actions []Operation
	for _, fn := range s.functions(dashboardDir) {
		if fn.Recv == nil || spelling(fn.Recv.List[0].Type) != "*Reader" || !fn.Name.IsExported() || fn.Name.Name == "VerifyAccountConsoleAuthority" {
			continue // The authority guard is used before reading account projections.
		}
		for _, call := range descendants[*ast.CallExpr](fn) {
			if spelling(call.Fun) != "r.invoke" {
				continue
			}
			if len(call.Args) != 7 {
				return nil, fatal("transport mapping", "dashboard Reader.%s r.invoke argument count %d at %s (want 7)", fn.Name.Name, len(call.Args), s.cite(call))
			}
			method := methodName(call.Args[2]) + " "
			if fn.Name.Name == "Read" {
				if method != "GET " || spelling(call.Args[1]) != "handler" || spelling(call.Args[3]) != "path" {
					return nil, fatal("transport mapping", "dashboard Reader Read mapping differs at %s", s.cite(call))
				}
				continue
			}
			path := strings.ReplaceAll(spelling(call.Args[3]), "\" + url.PathEscape(id) + \"", "{id}")
			path, err := strconv.Unquote(path)
			mustCensus(s.t, err)
			if err := match(method+path, call.Args[1], s.cite(call)); err != nil {
				return nil, err
			}
			action := "Reader." + fn.Name.Name
			actions = append(actions, Operation{action, []Site{s.cite(fn)}})
			s.recordSites(action, fn)
			keys[action] = method + path
		}
	}
	return actions, nil
}

func (s sourceTree) readerParity(routes dashboardView, keys map[string]string) error {
	fn := s.function(readerFile, "Read")
	body := fn.Body.List
	shape := func(node ast.Node) error {
		return fatal("Reader shape", "unrecognized dashboard Reader evidence at %s", s.cite(node))
	}
	if len(body) != 11 {
		return shape(fn)
	}
	for index, want := range []string{
		"if r == nil || r.cfg.Endpoint == \"\" {\n\treturn nil, &ReaderError{Status: http.StatusBadRequest}\n}",
		"var handler http.Handler", "var path, keys string", "var needsID bool", "limit := 100",
	} {
		if sourceForm(body[index]) != want {
			return shape(body[index])
		}
	}
	if sourceForm(body[7]) != "query, ok := readerQuery(in.Query, keys, limit)" ||
		sourceForm(body[8]) != "if !ok {\n\treturn nil, &ReaderError{Status: http.StatusBadRequest}\n}" {
		return shape(body[7])
	}
	dispatch, ok := body[5].(*ast.SwitchStmt)
	if !ok || dispatch.Init != nil || spelling(dispatch.Tag) != "in.Resource" {
		return shape(body[5])
	}
	tail, ok := body[9].(*ast.IfStmt)
	if !ok || tail.Init != nil || tail.Else != nil || spelling(tail.Cond) != "needsID" || len(tail.Body.List) != 2 ||
		sourceForm(tail.Body.List[0]) != "path += url.PathEscape(in.ID)" {
		return shape(body[9])
	}
	if sourceForm(body[6]) != "if (needsID && !readerID(in.ID)) || (!needsID && in.ID != \"\") {\n\treturn nil, &ReaderError{Status: http.StatusBadRequest}\n}" {
		return shape(body[6])
	}
	history, ok := tail.Body.List[1].(*ast.IfStmt)
	if !ok || history.Init != nil || history.Else != nil || len(history.Body.List) != 1 {
		return shape(tail.Body.List[1])
	}
	suffix, ok := strings.CutPrefix(sourceForm(history.Body.List[0]), "path += ")
	suffix, err := strconv.Unquote(suffix)
	if !ok || err != nil {
		return shape(history.Body.List[0])
	}
	var histories []string
	for _, test := range strings.Split(spelling(history.Cond), " || ") {
		resource, ok := strings.CutPrefix(test, "in.Resource == ")
		if !ok || !gotoken.IsIdentifier(resource) {
			return shape(history)
		}
		histories = append(histories, resource)
	}
	invoke := descendants[*ast.CallExpr](body[10])
	if len(invoke) != 1 || spelling(invoke[0].Fun) != "r.invoke" || len(invoke[0].Args) != 7 {
		return shape(body[10])
	}
	args := invoke[0].Args
	if spelling(args[1]) != "handler" || spelling(args[3]) != "path" || spelling(args[4]) != "in.ID" {
		return shape(invoke[0])
	}
	method := methodName(args[2])
	paths, err := s.accountPaths()
	if err != nil {
		return err
	}
	account := make(map[string]string)
	for _, item := range paths {
		account[item.resource] = item.path
	}
	expected, actual := evidence{}, evidence{}
	// If an edited checker stores routes under the same empty key, the surviving
	// citation can vary with map order.
	for key, route := range routes {
		switch key {
		case "GET /{$}", "GET /static/", "GET /api/avatar.svg", "GET /api/events", "GET /api/console/viewer", "ANY /",
			"ANY /api/prefs", "ANY /api/messages/{id}/body",
			"PUT /api/prefs", "GET /api/fact", "GET /api/messages/{id}/body":
			continue // Browser-only, methodless, and explicit-action registrations.
		}
		expected[key] = route.sites[0]
	}
	for _, stmt := range dispatch.Body.List {
		arm := stmt.(*ast.CaseClause)
		if len(arm.List) == 0 {
			if len(arm.Body) != 1 || sourceForm(arm.Body[0]) != "return nil, &ReaderError{Status: http.StatusBadRequest}" {
				return shape(arm)
			}
			continue // Default refuses an unknown resource.
		}
		if len(arm.Body) == 0 {
			return shape(arm)
		}
		bind, ok := arm.Body[0].(*ast.AssignStmt)
		if !ok || len(bind.Lhs) < 2 || len(bind.Lhs) > 3 || len(bind.Lhs) != len(bind.Rhs) ||
			spelling(bind.Lhs[0]) != "handler" || spelling(bind.Lhs[1]) != "path" || bind.Tok != gotoken.ASSIGN {
			return shape(arm.Body[0])
		}
		handler := handlerName(bind.Rhs[0])
		for _, id := range arm.List {
			resource := spelling(id)
			path, err := literal(bind.Rhs[1])
			needsID := len(bind.Rhs) == 3 && spelling(bind.Rhs[2]) == "true"
			start := 1
			if spelling(bind.Rhs[1]) == "accountPaths[in.Resource]" {
				if len(arm.Body) < 2 {
					return shape(arm)
				}
				path, ok = account[resource]
				if !ok {
					return fatal("Reader mapping", "dashboard Reader has no account path for %s at %s", resource, s.cite(id))
				}
				test, ok := strings.CutPrefix(sourceForm(arm.Body[1]), "needsID = in.Resource == ")
				if !ok || !gotoken.IsIdentifier(test) || spelling(bind.Rhs[0]) != "accountHandler(r.accounts, in.Resource)" {
					return shape(arm.Body[1])
				}
				needsID, start, err = resource == test, 2, nil
			}
			if err != nil || (len(bind.Lhs) == 3 && (spelling(bind.Lhs[2]) != "needsID" || !slices.Contains([]string{"true", "false"}, spelling(bind.Rhs[2])))) {
				return shape(bind)
			}
			for _, step := range arm.Body[start:] {
				form := sourceForm(step)
				if !strings.HasPrefix(form, "keys = ") && !strings.HasPrefix(form, "keys, limit = ") {
					return shape(step)
				}
			}
			if needsID {
				path += "{id}"
				if slices.Contains(histories, resource) {
					path += suffix
				}
			}
			key := method + " " + path
			if err := claim(actual, dashboardReader, key, s.cite(id)); err != nil {
				return err
			}
			if route, ok := routes[key]; ok && (route.handler != handler || (route.resource != "" && route.resource != resource)) {
				return fatal("Reader mapping", "dashboard Reader %s maps %q to %s at %s; HTTP registers %s at %s", resource, key, handler, s.cite(bind), route.handler, route.sites[0])
			}
			keys[resource] = key
		}
	}
	return difference("Reader parity", "dashboard Reader route", expected, actual)
}
func dashboardClasses(data []byte, surface Surface) ([]byte, error) {
	lines := fixtureLines(data)
	for i, line := range lines {
		row := strings.TrimSpace(line)
		if row == "" || strings.HasPrefix(row, "#") || strings.HasPrefix(row, "[") {
			continue
		}
		key, _, _ := strings.Cut(row, "\t")
		belongs := dashboardReader
		switch {
		case dashboardPattern.MatchString(key):
			belongs = dashboardHTTP
		case strings.HasPrefix(key, "Resource") && gotoken.IsIdentifier(key),
			strings.HasPrefix(key, "Reader.") && gotoken.IsIdentifier(strings.TrimPrefix(key, "Reader.")):
		default:
			return nil, fatal("assignment key domain", "unknown dashboard assignment domain for %q at %s:%d", key, dashboardClass, i+1)
		}
		if belongs != surface {
			lines[i] = ""
		}
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func readerClassParity(keys map[string]string, policy Policy, classes []byte) error {
	var rows [2]map[string]assignment
	for i, surface := range []Surface{dashboardReader, dashboardHTTP} {
		data, err := dashboardClasses(classes, surface)
		if err != nil {
			return err
		}
		rows[i], _, err = parseAssignments(surface, policy, dashboardClass, data)
		if err != nil {
			return err
		}
	}

	// Exchanging mappings inside one policy group is outside this comparison.
	group := func(row assignment) string {
		if row.question != "" {
			return questionPrefix + row.question
		}
		return row.clause.Family
	}
	var disagreements []string
	for _, resource := range slices.Sorted(maps.Keys(keys)) {
		key := keys[resource]
		if key == "" {
			continue
		}
		reader, hasReader := rows[0][resource]
		http, hasHTTP := rows[1][key]
		if !hasReader || !hasHTTP {
			return fatal("Reader classification", "dashboard Reader %s and HTTP %q require both assignments in %s", resource, key, dashboardClass)
		}
		if group(reader) != group(http) {
			disagreements = append(disagreements, fmt.Sprintf("dashboard Reader %s has group %q at %s:%d; HTTP %q has group %q at %s:%d",
				resource, group(reader), dashboardClass, reader.line, key, group(http), dashboardClass, http.line))
		}
	}
	if len(disagreements) != 0 {
		return fatal("Reader classification", "%s", strings.Join(disagreements, "\n"))
	}
	return nil
}
func checkReaderLinks(ops []Operation, keys, exceptions map[string]string) error {
	for _, op := range ops {
		link := keys[op.Key]
		reason, excepted := exceptions[op.Key]
		switch {
		case link == "" && strings.TrimSpace(reason) == "":
			return fatal("Reader link", "dashboard Reader %s is unlinked at %s", op.Key, op.Sites[0])
		case link != "" && excepted:
			return fatal("Reader link", "dashboard Reader %s links to %q at %s; its exception is stale", op.Key, link, op.Sites[0])
		}
	}
	return nil
}

func (s sourceTree) recordSites(key string, nodes ...ast.Node) {
	if s.siteNodes != nil {
		s.siteNodes[key] = nodes
	}
}

func (s sourceTree) checkSites(surface Surface, ops []Operation) error {
	for _, op := range ops {
		nodes := s.siteNodes[op.Key]
		if len(nodes) != len(op.Sites) {
			return fatal("site evidence", "%s %q has sites %v for %d source nodes", surface, op.Key, op.Sites, len(nodes))
		}
		seen := make(map[Site]bool)
		for i, at := range op.Sites {
			if seen[at] {
				return fatal("site evidence", "%s %q repeats site %s", surface, op.Key, at)
			}
			seen[at] = true
			pos := nodes[i].Pos()
			file := s.File(pos)
			// Count physical lines from the bytes parsed for the declaration,
			// registration or method, including any source edit.
			want := Site{file.Name(), 1 + bytes.Count(s.parsedBytes[file][:file.Offset(pos)], []byte("\n"))}
			if at != want {
				return fatal("site evidence", "%s %q cites %s; source evidence at %s", surface, op.Key, at, want)
			}
		}
	}
	return nil
}

func (s sourceTree) dashboardInput(surface Surface, keys map[string]string) ([]Operation, error) {
	s.siteNodes = make(map[string][]ast.Node)
	s.parsedBytes = make(map[*gotoken.File][]byte)
	routes := dashboardView{}
	if err := s.dashboardRoutes(routes); err != nil {
		return nil, err
	}
	if err := s.dashboardMethods(routes); err != nil {
		return nil, err
	}
	if surface == dashboardHTTP {
		var ops []Operation
		for _, key := range slices.Sorted(maps.Keys(routes)) {
			ops = append(ops, Operation{key, routes[key].sites})
		}
		return ops, s.checkSites(surface, ops)
	}
	resources, err := s.dashboardResources()
	if err != nil {
		return nil, err
	}
	actions, err := s.readerTransport(routes, keys)
	if err == nil {
		err = s.readerParity(routes, keys)
	}
	ops := append(resources, actions...)
	if err == nil {
		err = s.checkSites(surface, ops)
	}
	return ops, err
}
func requireBindings(t *testing.T, ops []Operation, policy Policy, file string, data []byte, surface Surface) {
	t.Helper()
	result, err := Join(surface, ops, policy, file, data)
	mustCensus(t, err)
	assignments, _ := readClassRows(data, policy)
	if surface == hookSurface {
		// The inherited assertion needs an owner-question control after the real join.
		assignments["synthetic"] = binding{question: "U06"}
		result = append(result, Classification{Operation: Operation{Key: "synthetic"}, OwnerQuestion: "U06"})
	}
	checkBindings(t, len(assignments), result, assignments)
}
func literalBindings(t *testing.T, surface Surface, first, second string, at Site) {
	policy := Policy{Clauses: []Clause{{Family: "Local status"}}}
	data := fmt.Sprintf("[Local status]\n%s\n# owner-question U06 — Decide views.\n[owner-question U06]\n%s\n", first, second)
	ops := []Operation{{first, []Site{at}}, {second, []Site{at}}}
	results, err := Join(surface, ops, policy, "synthetic.classes", []byte(data))
	mustCensus(t, err)
	checkBindings(t, len(ops), results, map[string]binding{first: {clause: Clause{Family: "Local status"}}, second: {question: "U06"}})
}
func (s sourceTree) witness(name, file, old, replacement, kind, diagnostic string, check func(sourceTree) error) {
	s.t.Run(name, func(t *testing.T) {
		s.t, s.file, s.old, s.replacement = t, file, old, replacement
		expectKind(t, name, kind, "operation inventory: "+diagnostic, check(s))
	})
}

func (s sourceTree) ticketPattern() error {
	routes := dashboardView{}
	if err := s.dashboardRoutes(routes); err != nil {
		return err
	}
	register := s.line(registerFile, accountLoop)
	paths, err := s.accountPaths()
	if err != nil {
		return err
	}
	for _, want := range []struct{ key, resource string }{
		{"GET /api/account/support/{id}", "ResourceAccountSupportTicket"},
		{"GET /api/account/support", "ResourceAccountSupport"},
	} {
		at := Site{File: accountFile}
		for _, item := range paths {
			if item.resource == want.resource {
				at = item.at
			}
		}
		if err := checkTicketRoute(routes, want.key, want.resource, register, at); err != nil {
			return err
		}
	}
	return nil
}

func checkTicketRoute(routes dashboardView, key, resource string, register, at Site) error {
	got := routes[key]
	if got.resource != resource || got.handler != "accountHandler" || !slices.Equal(got.sites, []Site{register, at}) {
		return fatal("ticket pattern", "dashboard HTTP missing %q for %s with accountHandler at %s and %s", key, resource, register, at)
	}
	return nil
}

func ticketRouteWitnesses(t *testing.T, tree sourceTree, register Site) {
	for _, row := range []struct{ name, key, resource, declaration string }{
		{"ticket", "GET /api/account/support/{id}", "ResourceAccountSupportTicket", `ResourceAccountSupportTicket: "/api/account/support/"`},
		{"support-list", "GET /api/account/support", "ResourceAccountSupport", `ResourceAccountSupport: "/api/account/support"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			at := tree.line(accountFile, row.declaration)
			exact := routeEvidence{handler: "accountHandler", resource: row.resource, sites: []Site{register, at}}
			t.Run("exact", func(t *testing.T) {
				mustCensus(t, checkTicketRoute(dashboardView{row.key: exact}, row.key, row.resource, register, at))
			})
			for _, miss := range []struct {
				name   string
				change func(*routeEvidence)
			}{
				{"wrong-resource", func(got *routeEvidence) { got.resource += "Other" }},
				{"wrong-handler", func(got *routeEvidence) { got.handler += "Other" }},
				{"wrong-physical-evidence", func(got *routeEvidence) {
					got.sites[1].Line++
				}},
				{"missing-site", func(got *routeEvidence) { got.sites = got.sites[:1] }},
				{"extra-site", func(got *routeEvidence) { got.sites = append(got.sites, at) }},
				{"duplicate-site", func(got *routeEvidence) { got.sites[1] = register }},
				{"far-values", func(got *routeEvidence) {
					got.resource, got.handler, got.sites = "ResourceSummary", "summaryHandler", []Site{{File: readerFile}}
				}},
			} {
				t.Run(miss.name, func(t *testing.T) {
					got := exact
					got.sites = slices.Clone(exact.sites)
					miss.change(&got)
					err := checkTicketRoute(dashboardView{row.key: got}, row.key, row.resource, register, at)
					expectKind(t, miss.name, "ticket pattern", fmt.Sprintf("operation inventory: dashboard HTTP missing %q for %s with accountHandler at %s and %s", row.key, row.resource, register, at), err)
				})
			}
		})
	}
}

func accountRouteWitnesses(src sourceTree, register Site) {
	const declaration = "var accountPaths = map[Resource]string{"
	const first = `ResourceAccountContext: "/api/account/context"`
	const last = `ResourceAccountClientsScan: "/api/account/clients/scan",`
	const support = `ResourceAccountSupport: "/api/account/support"`
	const ticket = `ResourceAccountSupportTicket: "/api/account/support/"`
	decl := src.line(accountFile, declaration)
	check := sourceTree.ticketPattern
	for _, row := range []struct {
		name, old, replacement string
		at                     Site
	}{
		{"missing-account-map", declaration, "var otherPaths = map[Resource]string{", src.line(accountFile, "package dashboard")},
		{"second-name", declaration, "var otherPaths, accountPaths = map[Resource]string{}, map[Resource]string{", src.line(accountFile, "package dashboard")},
		{"no-initializer", declaration, "var accountPaths map[Resource]string\nvar otherPaths = map[Resource]string{", decl},
		{"extra-initializer", declaration, "var accountPaths, otherPaths = map[Resource]string{}, map[Resource]string{", decl},
		{"non-composite", declaration, "var accountPaths = readPaths()\nvar otherPaths = map[Resource]string{", decl},
		{"wrong-map-type", declaration, "var accountPaths = map[int]string{", decl},
		{"unkeyed-entry", first, `"/api/account/context"`, src.line(accountFile, first)},
	} {
		src.witness(row.name, accountFile, row.old, row.replacement, "route shape", "dashboard handler expansion not recognized at "+row.at.String(), check)
	}
	src.witness("expansion-map-refusal", accountFile, declaration, "var accountPaths = map[int]string{", "route shape",
		"dashboard handler expansion not recognized at "+decl.String(), func(src sourceTree) error { return src.dashboardRoutes(dashboardView{}) })
	lastSite := src.line(accountFile, last)
	duplicate := Site{File: lastSite.File, Line: lastSite.Line + 1}
	src.witness("duplicate-resource", accountFile, last, last+"\n\t"+last, "ambiguous",
		fmt.Sprintf("ambiguous dashboard HTTP %q at %s\nfirst declared at %s", "ResourceAccountClientsScan", duplicate, lastSite), check)
	src.witness("malformed-expansion", accountFile, last, `ResourceAccountClientsScan: "/with space",`, "route shape",
		fmt.Sprintf("dashboard HTTP malformed pattern %q at %s", "GET /with space", register), check)
	supportSite := src.line(accountFile, support)
	src.witness("support-prefix", accountFile, support, `ResourceAccountSupport: "/api/account/list"`, "ticket pattern",
		fmt.Sprintf("dashboard HTTP missing %q for ResourceAccountSupport with accountHandler at %s and %s", "GET /api/account/support", register, supportSite), check)
	src.witness("missing-support", accountFile, support+",", "", "ticket pattern",
		fmt.Sprintf("dashboard HTTP missing %q for ResourceAccountSupport with accountHandler at %s and %s", "GET /api/account/support", register, Site{File: accountFile}), check)
	const loop = "for resource, path := range accountPaths {"
	src.witness("extra-loop-statement", registerFile, accountLoop, accountLoop+"; finish()", "route shape",
		fmt.Sprintf("dashboard handler expansion not recognized at %s (registration at %s)", src.line(registerFile, loop), register), check)
	src.t.Run("preceding-range", func(t *testing.T) {
		moved := src
		moved.t, moved.file, moved.old = t, registerFile, loop
		moved.replacement = "for range accountPaths {}; " + loop
		mustCensus(t, moved.ticketPattern())
	})
	src.t.Run("account-endpoints", func(t *testing.T) {
		data := strings.Join(fixtureLines(censusBytes(t, src.root, accountFile)), "\n")
		header, tail := splitSource(t, accountFile, data, declaration)
		body, rest, _ := strings.Cut(tail, "\n}")
		middle := strings.Replace(body, ticket+",", "", 1)
		middle = strings.Replace(middle, support+",", "", 1)
		const schema = "const AccountSchema"
		imports, declarations := splitSource(t, accountFile, header+rest, schema)
		moved := src
		moved.t, moved.file, moved.old = t, accountFile, data
		moved.replacement = imports + declaration + "\n\t" + ticket + "," + middle + "\n\t" + support + ",\n}\n\n" + schema + declarations
		mustCensus(t, moved.ticketPattern())
	})
	src.t.Run("account-map-without-loop", func(t *testing.T) {
		fixture := src
		fixture.t, fixture.root = t, t.TempDir()
		mustCensus(t, os.MkdirAll(filepath.Join(fixture.root, dashboardDir), 0o700))
		const packageLine = "package dashboard"
		_, tail, _ := bytes.Cut(censusBytes(t, src.root, accountFile), []byte(packageLine))
		lineEnd, _, _ := bytes.Cut(tail, []byte("\n"))
		preamble := packageLine + string(lineEnd) + "\n"
		mustCensus(t, os.WriteFile(filepath.Join(fixture.root, registerFile), []byte(preamble+"// "+accountLoop), 0o600))
		mustCensus(t, os.WriteFile(filepath.Join(fixture.root, accountFile), []byte(preamble), 0o600))
		expectKind(t, "account-map-without-loop", "route shape",
			"operation inventory: dashboard handler expansion not recognized at "+fixture.line(accountFile, packageLine).String(), fixture.ticketPattern())
	})
}

func (s sourceTree) dashboardParity() error {
	routes := dashboardView{}
	if err := s.dashboardRoutes(routes); err != nil {
		return err
	}
	if err := s.dashboardMethods(routes); err != nil {
		return err
	}
	return s.readerParity(routes, make(map[string]string))
}

func readerClassWitnesses(tree sourceTree, policy Policy, classes []byte) {
	tree.t.Run("reader-classification", func(t *testing.T) {
		const fixture = "# owner-question U01 — First question\n# owner-question U02 — Second question\n" +
			"[First]\nResourceFirst\nResourcePeer\nResourceUnbound\nGET /one\nGET /peer\n" +
			"[Second]\nResourceSecond\nGET /two\n" +
			"[owner-question U01]\nResourceQuestion\nGET /question\n[owner-question U02]\nGET /other-question\n"
		synthetic := Policy{Clauses: []Clause{{Family: "First"}, {Family: "Second"}}}
		const classified = "[First]\nResourceFirst\nGET /one\n"
		for _, row := range []struct{ name, input, kind, diagnostic string }{
			{"projection-error", "Unknown", "assignment key domain", `unknown dashboard assignment domain for "Unknown" at testdata/dashboard.classes:4`},
			{"reader-parse-error", "ResourcePeer\t1", "site annotation", "invalid dashboard Reader registration site count at testdata/dashboard.classes:4"},
			{"http-parse-error", "GET /peer\t1", "site annotation", "invalid dashboard HTTP registration site count at testdata/dashboard.classes:4"},
		} {
			t.Run(row.name, func(t *testing.T) {
				keys := map[string]string{"ResourceFirst": "GET /one"}
				err := readerClassParity(keys, synthetic, []byte(classified+row.input+"\n"))
				expectKind(t, row.name, row.kind, "operation inventory: "+row.diagnostic, err)
			})
		}
		t.Run("cross-group", func(t *testing.T) {
			keys := map[string]string{"ResourceFirst": "GET /two", "ResourceSecond": "GET /one"}
			expectKind(t, "swapped groups", "Reader classification",
				"operation inventory: dashboard Reader ResourceFirst has group \"First\" at testdata/dashboard.classes:4; HTTP \"GET /two\" has group \"Second\" at testdata/dashboard.classes:11\n"+
					"dashboard Reader ResourceSecond has group \"Second\" at testdata/dashboard.classes:10; HTTP \"GET /one\" has group \"First\" at testdata/dashboard.classes:7",
				readerClassParity(keys, synthetic, []byte(fixture)))
		})
		t.Run("same-group", func(t *testing.T) {
			keys := map[string]string{"ResourceFirst": "GET /peer", "ResourcePeer": "GET /one", "ResourceQuestion": "GET /question"}
			mustCensus(t, readerClassParity(keys, synthetic, []byte(fixture)))
		})
		t.Run("no-key", func(t *testing.T) {
			at := Site{readerFile, 1}
			ops := []Operation{{"ResourceUnbound", []Site{at}}}
			exceptions := map[string]string{"ResourceUnbound": "This synthetic Reader operation has no HTTP route."}
			mustCensus(t, checkReaderLinks(ops, nil, exceptions))
			expectKind(t, "unlisted missing link", "Reader link", "operation inventory: dashboard Reader ResourceUnbound is unlinked at "+at.String(), checkReaderLinks(ops, nil, nil))
			expectKind(t, "stale exception", "Reader link", "operation inventory: dashboard Reader ResourceUnbound links to \"GET /one\" at "+at.String()+"; its exception is stale",
				checkReaderLinks(ops, map[string]string{"ResourceUnbound": "GET /one"}, exceptions))
			mustCensus(t, readerClassParity(map[string]string{"ResourceUnbound": ""}, synthetic, []byte(fixture)))
		})
		for _, pair := range [][2]string{{"ResourceMissing", "GET /one"}, {"ResourceFirst", "GET /missing"}} {
			t.Run("missing-"+pair[0], func(t *testing.T) {
				want := fmt.Sprintf("operation inventory: dashboard Reader %s and HTTP %q require both assignments in %s", pair[0], pair[1], dashboardClass)
				expectKind(t, "missing assignment", "Reader classification", want,
					readerClassParity(map[string]string{pair[0]: pair[1]}, synthetic, []byte(fixture)))
			})
		}
		t.Run("cross-question", func(t *testing.T) {
			expectKind(t, "changed owner question", "Reader classification",
				"operation inventory: dashboard Reader ResourceQuestion has group \"owner-question U01\" at testdata/dashboard.classes:13; HTTP \"GET /other-question\" has group \"owner-question U02\" at testdata/dashboard.classes:16",
				readerClassParity(map[string]string{"ResourceQuestion": "GET /other-question"}, synthetic, []byte(fixture)))
		})
		for _, row := range []struct{ name, move, readerRow, key, readerGroup, httpGroup string }{
			{"action", "Reader.RevealFact", "Reader.RevealFact", "GET /api/fact", "Local status", "Fact assertions/history"},
			{"refinement", "GET /api/prefs", "ResourcePreferences\t2", "GET /api/prefs", "owner-question U06", "Local status"},
		} {
			t.Run(row.name, func(t *testing.T) {
				src := tree
				src.t = t
				keys := make(map[string]string)
				_, err := src.dashboardInput(dashboardReader, keys)
				mustCensus(t, err)
				changed := editLine(t, classes, row.move, "")
				changed = editLine(t, changed, "[Local status]", "[Local status]\n"+row.move)
				resource, _, _ := strings.Cut(row.readerRow, "\t")
				want := fmt.Sprintf("operation inventory: dashboard Reader %s has group %q at %s:%d; HTTP %q has group %q at %s:%d",
					resource, row.readerGroup, dashboardClass, lineOf(t, changed, row.readerRow),
					row.key, row.httpGroup, dashboardClass, lineOf(t, changed, row.key))
				expectKind(t, row.name, "Reader classification", want, readerClassParity(keys, policy, changed))
			})
		}
	})
}

func accountScopeWitnesses(tree sourceTree, check func(sourceTree) error) {
	tree.t.Run("account-scope", func(t *testing.T) {
		const declaration = "var accountPaths = map[Resource]string{"
		const scan = `ResourceAccountClientsScan: "/api/account/clients/scan",`
		src := tree
		src.t = t
		_, after := splitSource(t, accountFile, strings.Join(fixtureLines(censusBytes(t, tree.root, accountFile)), "\n"), declaration)
		mapBody, _ := splitSource(t, accountFile, after, "\n}\n\ntype accountCollector")
		original := declaration + mapBody + "\n}"
		local := "var unrelated = 1\n\nfunc earlierPaths() {\n" + strings.ReplaceAll(original, ": ", ":  ") + "\n_ = accountPaths\n}\n\n"
		t.Run("healthy", func(t *testing.T) {
			src := src
			src.t = t
			mustCensus(t, check(src))
		})
		t.Run("earlier-local", func(t *testing.T) {
			src := src
			src.t, src.file, src.old, src.replacement = t, accountFile, original, local+original
			mustCensus(t, check(src))
		})
		t.Run("earlier-package-prefix", func(t *testing.T) {
			src := src
			src.t, src.file, src.old, src.replacement = t, accountFile, declaration, "var accountPathsBackup = map[Resource]string{}\n"+declaration
			mustCensus(t, check(src))
		})
		changed := strings.Replace(original, scan, strings.Replace(scan, "/api/account/clients/scan", "/local/discovery/wrong", 1), 1)
		register := src.line(registerFile, `mux.Handle("GET "+path,`)
		mapped := src.line(accountFile, scan)
		mapped.Line += strings.Count(local, "\n")
		src.witness("package-drift", accountFile, original, local+changed, "unclassified",
			fmt.Sprintf("unclassified dashboard HTTP \"GET /local/discovery/wrong\" at %s\nalso registered at %s", register, mapped), check)

		const loop = "for resource, path := range accountPaths {"
		t.Run("non-declarations", func(t *testing.T) {
			src := src
			src.t, src.file, src.old = t, registerFile, loop
			src.replacement = "var _ func(accountPaths int)\n\taccountPaths = accountPaths\n\tfor _, accountPaths = range []map[Resource]string{accountPaths} {}\n\t" + loop
			mustCensus(t, check(src))
		})
		for _, row := range []struct{ name, declaration string }{
			{"variable", "var accountPaths = make(map[Resource]string)"},
			{"short", "accountPaths := make(map[Resource]string)"},
			{"range-key", "for accountPaths := range accountPaths {}"},
			{"range-value", "for _, accountPaths := range accountPaths {}"},
		} {
			src.witness(row.name, registerFile, loop, row.declaration+"\n\t"+loop, "unsupported shadow",
				"dashboard registration has unsupported shadow of accountPaths at "+src.line(registerFile, loop).String(), check)
		}
		const signature = "func Register(mux *http.ServeMux, cfg Config)"
		src.witness("parameter", registerFile, signature, "func Register(mux *http.ServeMux, cfg Config, accountPaths map[Resource]string)",
			"unsupported shadow", "dashboard registration has unsupported shadow of accountPaths at "+src.line(registerFile, signature).String(), check)

		registerSource := strings.Join(fixtureLines(censusBytes(t, tree.root, registerFile)), "\n")
		before, after := splitSource(t, registerFile, registerSource, loop)
		shadow := Site{registerFile, strings.Count(before, "\n") + 2}
		for _, row := range []struct{ name, declaration string }{
			{"nested-parameter", "_ = func(\n\t\taccountPaths int,\n\t) {}"},
			{"named-result", "_ = func() (\n\t\taccountPaths int,\n\t) { return 0 }"},
		} {
			t.Run(row.name, func(t *testing.T) {
				for _, ending := range []struct{ name, separator string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
					t.Run(ending.name, func(t *testing.T) {
						src := src
						src.t, src.root = t, t.TempDir()
						mustCensus(t, os.MkdirAll(filepath.Join(src.root, dashboardDir), 0o700))
						write := func(file, text string) {
							data := []byte(strings.ReplaceAll(text, "\n", ending.separator))
							mustCensus(t, os.WriteFile(filepath.Join(src.root, file), data, 0o600))
						}
						for _, file := range []string{accountFile, bodyFile} {
							write(file, strings.Join(fixtureLines(censusBytes(t, tree.root, file)), "\n"))
						}
						withDeclaration := func(declaration string) string {
							return before + declaration + "\n\t" + loop + after
						}
						write(registerFile, withDeclaration(strings.Replace(row.declaration, "accountPaths", "otherPaths", 1)))
						mustCensus(t, check(src))
						write(registerFile, withDeclaration(row.declaration))
						expectKind(t, row.name, "unsupported shadow", "operation inventory: dashboard registration has unsupported shadow of accountPaths at "+shadow.String(), check(src))
					})
				}
			})
		}
	})
}

func readerShapeWitnesses(tree sourceTree) {
	tree.t.Run("reader-shape", func(t *testing.T) {
		src := tree
		src.t = t
		t.Run("healthy", func(t *testing.T) {
			src := src
			src.t = t
			mustCensus(t, src.dashboardParity())
			_, err := src.dashboardInput(dashboardReader, make(map[string]string))
			mustCensus(t, err)
		})
		const read = "func (r *Reader) Read("
		const tail = "if needsID {"
		const history = "if in.Resource == ResourceMemoryHistory || in.Resource == ResourceFactHistory {"
		const call = "return r.invoke(ctx, handler, http.MethodGet, path, in.ID, query, nil)"
		const account = "handler, path = accountHandler(r.accounts, in.Resource), accountPaths[in.Resource]"
		const accountID = "needsID = in.Resource == ResourceAccountSupportTicket"
		const summary = `handler, path = summaryHandler(r.summary), "/api/summary"`
		const transcript = `handler, path, needsID = transcriptPageHandler(r.cfg), "/api/transcripts/", true`
		const query = "query, ok := readerQuery(in.Query, keys, limit)"
		const bad = "return nil, &ReaderError{Status: http.StatusBadRequest}"
		const fallback = "default:\n\t\t" + bad
		const dispatch = "switch in.Resource {"
		_, after := splitSource(t, readerFile, strings.Join(fixtureLines(censusBytes(t, tree.root, readerFile)), "\n"), dispatch)
		dispatchBody, _ := splitSource(t, readerFile, after, "\n\t}\n\tif (needsID")
		for _, row := range []struct{ name, old, replacement, site string }{
			{"body-count", "limit := 100", "limit := 100\n\t_ = r", read},
			{"prologue-guard", `if r == nil || r.cfg.Endpoint == "" {`, "if r == nil {", ""},
			{"prologue-handler", "var handler http.Handler", "var handler http.Handler = nil", ""},
			{"prologue-path", "var path, keys string", "var keys, path string", ""},
			{"prologue-id", "var needsID bool", "var needsID bool = false", ""},
			{"prologue-limit", "limit := 100", "limit := 101", ""},
			{"query", query, "query, ok := readerQuery(in.Query, keys, 100)", ""},
			{"query-guard", "if !ok {\n\t\t" + bad, "if ok {\n\t\t" + bad, query},
			{"dispatch-type", dispatch + dispatchBody + "\n\t}", "{}", dispatch},
			{"dispatch-init", dispatch, "switch _ = r; in.Resource {", ""},
			{"dispatch-tag", dispatch, "switch in.ID {", ""},
			{"id-tail-type", tail, "for needsID {", ""},
			{"id-tail-init", tail, "if _ = r; needsID {", ""},
			{"id-tail-else", "\n\t\t}\n\t}\n\t" + call, "\n\t\t}\n\t} else {}\n\t" + call, tail},
			{"id-tail-count", "\n\t\t}\n\t}\n\t" + call, "\n\t\t}\n\t\t_ = r\n\t}\n\t" + call, tail},
			{"id-tail-condition", tail, "if !needsID {", ""},
			{"id-tail-escape", "path += url.PathEscape(in.ID)", "path += in.ID", tail},
			{"id-validation", "if (needsID && !readerID(in.ID))", "if (needsID && in.ID != \"\")", ""},
			{"history-type", history, "for in.Resource == ResourceMemoryHistory {", ""},
			{"history-init", history, "if _ = r; in.Resource == ResourceMemoryHistory || in.Resource == ResourceFactHistory {", ""},
			{"history-else", "\n\t\t}\n\t}\n\t" + call, "\n\t\t} else {}\n\t}\n\t" + call, history},
			{"history-count", `path += "/history"`, "path += \"/history\"\n\t\t\t_ = r", history},
			{"history-prefix", `path += "/history"`, `"/history"`, ""},
			{"history-literal", `path += "/history"`, "path += path", ""},
			{"history-condition", history, "if needsID {", ""},
			{"history-identifier", history, "if in.Resource == (ResourceMemoryHistory) {", ""},
			{"invoke-count", call, "return r.invoke(ctx, handler, http.MethodGet, path, in.ID, query, []byte(path))", ""},
			{"invoke-name", call, strings.Replace(call, "r.invoke", "r.other", 1), ""},
			{"invoke-arity", call, strings.Replace(call, ", nil", "", 1), ""},
			{"invoke-handler", call, strings.Replace(call, ", handler,", ", nil,", 1), ""},
			{"invoke-path", call, strings.Replace(call, ", path,", ", in.ID,", 1), ""},
			{"invoke-id", call, strings.Replace(call, ", in.ID,", ", path,", 1), ""},
			{"default-count", fallback, fallback + "\n\t\t_ = r", ""},
			{"default-return", fallback, "default:\n\t\treturn nil, nil", ""},
			{"arm-count", summary, "", "case ResourceSummary:"},
			{"bind-type", summary, "summaryHandler(r.summary)", ""},
			{"bind-few-targets", summary, "handler = summaryHandler(r.summary)", ""},
			{"bind-many-targets", summary, "handler, path, needsID, keys = summaryHandler(r.summary), \"/api/summary\", false, \"\"", ""},
			{"bind-unbalanced", summary, "handler, path = summaryHandler(r.summary)", ""},
			{"bind-handler", summary, strings.Replace(summary, "handler,", "other,", 1), ""},
			{"bind-path", summary, strings.Replace(summary, "path =", "other =", 1), ""},
			{"bind-assignment", summary, strings.Replace(summary, " = ", " := ", 1), ""},
			{"bind-literal", summary, strings.Replace(summary, `"/api/summary"`, "in.ID", 1), ""},
			{"bind-id-target", transcript, strings.Replace(transcript, "needsID", "other", 1), ""},
			{"bind-id-value", transcript, strings.Replace(transcript, ", true", ", needsID", 1), ""},
			{"account-count", accountID, "", "case ResourceAccountContext,"},
			{"account-id-prefix", accountID, "needsID", ""},
			{"account-id-value", accountID, accountID + " || needsID", ""},
			{"account-handler", account, strings.Replace(account, "r.accounts, in.Resource", "r.accounts, ResourceAccountSupport", 1), accountID},
			{"arm-steps", summary, summary + "\n\t\tpath = \"/other\"", ""},
		} {
			site := row.site
			at := src.line(readerFile, row.old)
			if site != "" {
				at = src.line(readerFile, site)
			}
			if row.name == "arm-steps" {
				at.Line++
			}
			src.witness(row.name, readerFile, row.old, row.replacement, "Reader shape",
				"unrecognized dashboard Reader evidence at "+at.String(), sourceTree.dashboardParity)
		}
		src.witness("account-key", readerFile, "case ResourceAccountContext,", "case ResourceUnknownAccount,",
			"Reader mapping", "dashboard Reader has no account path for ResourceUnknownAccount at "+src.line(readerFile, "case ResourceAccountContext,").String(), sourceTree.dashboardParity)
		src.witness("account-map", accountFile, "var accountPaths = map[Resource]string{", "var accountPaths = map[int]string{",
			"route shape", "dashboard handler expansion not recognized at "+src.line(accountFile, "var accountPaths = map[Resource]string{").String(),
			func(src sourceTree) error { return src.readerParity(dashboardView{}, make(map[string]string)) })
		summaryCase := src.line(readerFile, "case ResourceSummary:")
		src.witness("duplicate-key", readerFile, "case ResourceSummary:", "case ResourceSummary, ResourceExtra:",
			"ambiguous", fmt.Sprintf("ambiguous dashboard Reader \"GET /api/summary\" at %s\nfirst declared at %s", summaryCase, summaryCase), sourceTree.dashboardParity)
		t.Run("account-resource", func(t *testing.T) {
			src := src
			src.t = t
			routes := dashboardView{}
			mustCensus(t, src.dashboardRoutes(routes))
			mustCensus(t, src.dashboardMethods(routes))
			const key = "GET /api/account/context"
			route := routes[key]
			route.resource = "ResourceOther"
			routes[key] = route
			expectKind(t, "account resource", "Reader mapping", fmt.Sprintf(
				"operation inventory: dashboard Reader ResourceAccountContext maps %q to accountHandler at %s; HTTP registers accountHandler at %s",
				key, src.line(readerFile, account), src.line(registerFile, `mux.Handle("GET "+path,`)),
				src.readerParity(routes, make(map[string]string)))
		})
		for _, row := range []struct{ name, replacement string }{
			{"transport-method", strings.Replace(call, "http.MethodGet", "http.MethodPut", 1)},
			{"transport-handler", strings.Replace(call, ", handler,", ", nil,", 1)},
			{"transport-path", strings.Replace(call, ", path,", ", in.ID,", 1)},
		} {
			src.witness(row.name, readerFile, call, row.replacement, "transport mapping",
				"dashboard Reader Read mapping differs at "+src.line(readerFile, call).String(),
				func(src sourceTree) error {
					_, err := src.readerTransport(dashboardView{}, make(map[string]string))
					return err
				})
		}
		const actionCall = `r.invoke(ctx, factRevealHandler(r.cfg), http.MethodGet, "/api/fact", "",` + "\n\t\t" +
			`url.Values{"subject": {subject}, "predicate": {predicate}}, nil)`
		src.witness("transport-argument-count", readerFile, actionCall, "r.invoke(ctx)", "transport mapping",
			"dashboard Reader.RevealFact r.invoke argument count 1 at "+src.line(readerFile, actionCall).String()+" (want 7)",
			func(src sourceTree) error {
				_, err := src.dashboardInput(dashboardReader, make(map[string]string))
				return err
			})
		const themeCall = `r.invoke(ctx, prefsHandler(r.cfg), http.MethodPut, "/api/prefs", "", nil, body)`
		src.witness("transport-extra-argument", readerFile, themeCall, strings.TrimSuffix(themeCall, ")")+", nil)", "transport mapping",
			"dashboard Reader.StoreTheme r.invoke argument count 8 at "+src.line(readerFile, themeCall).String()+" (want 7)",
			func(src sourceTree) error {
				_, err := src.dashboardInput(dashboardReader, make(map[string]string))
				return err
			})
	})
}

func TestStandaloneDashboardOperations(t *testing.T) {
	tree := newSourceTree(t)
	if !t.Run("ticket-pattern", func(t *testing.T) {
		src := tree
		src.t = t
		mustCensus(t, src.ticketPattern())
		const guard = "if resource == ResourceAccountSupportTicket {\n\t\t\tpath += \"{id}\"\n\t\t}"
		const ticket = `ResourceAccountSupportTicket: "/api/account/support/"`
		register, prefix := tree.line(registerFile, accountLoop), tree.line(accountFile, ticket)
		for _, row := range []struct {
			name, change string
			removed      int
		}{
			{"removed", "", 2},
			{"wrong-guard", strings.Replace(guard, "ResourceAccountSupportTicket", "ResourceAccountSupport", 1), 0},
			{"wrong-suffix", strings.Replace(guard, "{id}", "{other}", 1), 0},
		} {
			at := register
			at.Line -= row.removed
			src.witness(row.name, registerFile, guard, row.change, "route shape", fmt.Sprintf("dashboard handler expansion not recognized at %s (registration at %s)", tree.line(registerFile, "for resource, path := range accountPaths"), at), sourceTree.ticketPattern)
		}
		src.witness("prefix", accountFile, ticket, strings.Replace(ticket, "/support/", "/tickets/", 1), "ticket pattern", fmt.Sprintf("dashboard HTTP missing \"GET /api/account/support/{id}\" for ResourceAccountSupportTicket with accountHandler at %s and %s", register, prefix), sourceTree.ticketPattern)
		t.Run("moved", func(t *testing.T) {
			moved := src
			moved.t, moved.file, moved.old, moved.replacement = t, accountFile, ticket, "\n\t"+ticket
			mustCensus(t, moved.ticketPattern())
			_, err := moved.dashboardInput(dashboardHTTP, nil)
			mustCensus(t, err)
		})
		ticketRouteWitnesses(t, src, register)
		accountRouteWitnesses(src, register)
	}) || !t.Run("reader-parity", func(t *testing.T) {
		src := tree
		src.t = t
		mustCensus(t, src.dashboardParity())
		const summary = `handler, path = summaryHandler(r.summary), "/api/summary"`
		const transcript = `handler, path, needsID = transcriptPageHandler(r.cfg), "/api/transcripts/", true`
		const history = "in.Resource == ResourceMemoryHistory || in.Resource == ResourceFactHistory"
		src.witness("handler", readerFile, summary, strings.Replace(summary, "summaryHandler(r.summary)", "selfHandler(r.cfg)", 1), "Reader mapping",
			fmt.Sprintf("dashboard Reader ResourceSummary maps \"GET /api/summary\" to selfHandler at %s; HTTP registers summaryHandler at %s", tree.line(readerFile, summary), tree.line(registerFile, `mux.Handle("GET /api/summary",`)), sourceTree.dashboardParity)
		for _, row := range []struct{ name, file, old, change, key string }{
			{"path", readerFile, summary, strings.Replace(summary, "/api/summary", "/api/elsewhere", 1), "GET /api/summary"},
			{"id", readerFile, transcript, strings.Replace(transcript, "true", "false", 1), "GET /api/transcripts/{id}"},
			{"history", readerFile, history, "in.Resource == ResourceMemoryHistory", "GET /api/facts/{id}/history"},
			{"missing", readerFile, "case ResourceSummary:\n\t\t" + summary + "\n\t", "", "GET /api/summary"},
			{"extra", registerFile, `mux.Handle("GET /api/summary",`, "mux.Handle(\"GET /far/extra\", nil)\n\t" + `mux.Handle("GET /api/summary",`, "GET /far/extra"},
		} {
			marker := "mux.Handle(" + strconv.Quote(row.key) + ","
			if row.name == "extra" {
				marker = row.old
			}
			src.witness(row.name, row.file, row.old, row.change, "Reader parity", fmt.Sprintf("dashboard Reader route missing %q at %s", row.key, tree.line(registerFile, marker)), sourceTree.dashboardParity)
		}
		const httpSummary = `mux.Handle("GET /api/summary", secure(cfg, session, summaryHandler(newSummaryCollector(cfg))))`
		src.witness("extra-reader", registerFile, httpSummary, "", "Reader parity", "dashboard Reader route unexpected \"GET /api/summary\" at "+tree.line(readerFile, "case ResourceSummary:").String(), sourceTree.dashboardParity)
	}) {
		return
	}
	policy, err := ReadPolicy(tree.root)
	mustCensus(t, err)
	classes := censusBytes(t, ".", dashboardClass)
	readerClassWitnesses(tree, policy, classes)
	readerShapeWitnesses(tree)
	t.Run("outer-dashboard", func(t *testing.T) {
		src := tree
		src.t = t
		const summaryCall = `mux.Handle("GET /api/summary",`
		src.witness("route-refusal", registerFile, summaryCall, "mux.Handle(computed, nil)\n\t"+summaryCall, "route shape",
			"dashboard handler expansion not recognized at "+src.line(registerFile, summaryCall).String(), sourceTree.dashboardParity)
		const putCase = "case http.MethodPut:"
		src.witness("method-refusal", registerFile, putCase, "case http.MethodPatch:", "method coverage",
			fmt.Sprintf("dashboard method coverage for /api/prefs missing %q at %s", "PUT", src.cite(src.function(registerFile, "prefsHandler"))), sourceTree.dashboardParity)
		const action = `factRevealHandler(r.cfg), http.MethodGet, "/api/fact"`
		src.witness("action-refusal", readerFile, action, `factRevealHandler(r.cfg), http.MethodGet, "/api/far"`, "transport mapping",
			fmt.Sprintf("dashboard Reader %q has no matching factRevealHandler registration at %s", "GET /api/far", src.line(readerFile, action)),
			func(src sourceTree) error {
				_, err := src.dashboardInput(dashboardReader, make(map[string]string))
				return err
			})
	})
	for _, surface := range []Surface{dashboardHTTP, dashboardReader} {
		if !t.Run(string(surface), func(t *testing.T) {
			src := tree
			src.t = t
			keys := make(map[string]string)
			ops, err := src.dashboardInput(surface, keys)
			mustCensus(t, err)
			data, err := dashboardClasses(classes, surface)
			mustCensus(t, err)
			requireBindings(t, ops, policy, dashboardClass, data, surface)
			if surface == dashboardReader {
				t.Run("classification", func(t *testing.T) {
					// Every current Reader operation has a corresponding HTTP route.
					mustCensus(t, checkReaderLinks(ops, keys, nil))
					mustCensus(t, readerClassParity(keys, policy, classes))
				})
			}
		}) {
			return
		}
	}
	resources := func(src sourceTree) error { _, err := src.dashboardResources(); return err }
	methods := func(src sourceTree) error {
		view := dashboardView{}
		if err := src.dashboardRoutes(view); err != nil {
			return err
		}
		return src.dashboardMethods(view)
	}
	t.Run("resource-bindings", func(t *testing.T) { mustCensus(t, resources(tree)) })
	t.Run("concrete-methods", func(t *testing.T) { mustCensus(t, methods(tree)) })
	for _, row := range []struct{ name, path, handler, file string }{
		{"preferences", "/api/prefs", "prefsHandler", registerFile},
		{"preview", "/api/messages/{id}/body", "messageBodyHandler", bodyFile},
	} {
		registration := fmt.Sprintf("mux.Handle(%q, secure(cfg, session, %s(cfg)))", row.path, row.handler)
		tree.witness("method-handler/"+row.name, registerFile, registration, strings.Replace(registration, row.handler, "selfHandler", 1), "method registration",
			fmt.Sprintf("dashboard route %q registers selfHandler at %s; expected %s at %s", row.path, tree.line(registerFile, registration),
				row.handler, tree.cite(tree.function(row.file, row.handler))), methods)
	}
	const dispatch = "switch r.Method {"
	for _, row := range []struct {
		name, before, mention string
		shift                 int
	}{
		{"positive", "if r.Method == http.MethodPatch { w.WriteHeader(http.StatusNoContent); return }", "r.Method", 0},
		{"second-switch", "switch r.Method {}", "r.Method", 1},
		{"nested-literal", "_ = func() { _ = r.Method }", "r.Method", 0},
		{"call-argument", "observe(http.MethodPatch)", "http.MethodPatch", 0},
	} {
		at := tree.line(registerFile, dispatch)
		at.Line += row.shift
		tree.witness("method-shape/"+row.name, registerFile, dispatch, row.before+"\n\t\t"+dispatch, "method shape",
			fmt.Sprintf("unsupported dashboard method use %s at %s", row.mention, at), methods)
	}
	const allow = `w.Header().Set("Allow", http.MethodGet)`
	t.Run("method-allow-matching", func(t *testing.T) { mustCensus(t, methods(tree)) })
	tree.witness("method-allow-mismatch", bodyFile, allow, strings.Replace(allow, "MethodGet", "MethodPatch", 1), "method shape",
		"dashboard Allow uses http.MethodPatch; guard uses http.MethodGet at "+tree.line(bodyFile, allow).String(), methods)
	const enum = "\tResourceAccountClientsScan\n)"
	for _, row := range []struct{ leaf, resource string }{{"unbound-resource", "ResourceExtra"}, {"unbound-resource/far", "ResourceFarFromAnyBinding"}} {
		at := tree.line(readerFile, enum)
		tree.witness(row.leaf, readerFile, enum, "\t"+row.resource+"\n"+enum, "read binding", fmt.Sprintf("dashboard Reader binding missing %q at %s", row.resource, at), resources)
	}
	t.Run("resource-line-move", func(t *testing.T) {
		src := tree
		src.t, src.file, src.old, src.replacement = t, readerFile, enum, "\n"+enum
		ops, err := src.dashboardInput(dashboardReader, make(map[string]string))
		mustCensus(t, err)
		at := tree.line(readerFile, enum)
		at.Line++
		if !slices.ContainsFunc(ops, func(op Operation) bool { return op.Key == "ResourceAccountClientsScan" && op.Sites[0] == at }) {
			t.Fatalf("moved resource declaration must cite %s", at)
		}
	})
	const pref = "case ResourcePreferences:"
	tree.witness("unbound-resource/reverse", readerFile, pref, "case ResourcePreferences, ResourceExtra:", "read binding", "dashboard Reader binding unexpected \"ResourceExtra\" at "+tree.line(readerFile, pref).String(), resources)
	join := func(src sourceTree, data []byte) error {
		ops, err := src.dashboardInput(dashboardHTTP, nil)
		if err != nil {
			return err
		}
		filtered, err := dashboardClasses(data, dashboardHTTP)
		if err != nil {
			return err
		}
		_, err = Join(dashboardHTTP, ops, policy, dashboardClass, filtered)
		return err
	}
	accountScopeWitnesses(tree, func(src sourceTree) error { return join(src, classes) })
	const account = "ResourceAccountClientsScan: \"/api/account/clients/scan\","
	const scan = "GET /api/account/clients/scan"
	register, mapped := tree.line(registerFile, accountLoop), tree.line(accountFile, account)
	for _, path := range []string{"/api/account/example", "/far/outside/account"} {
		tree.witness("account-expansion"+path, accountFile, account, "ResourceExtra: "+strconv.Quote(path)+",\n\t"+account, "unclassified", fmt.Sprintf("unclassified dashboard HTTP %q at %s\nalso registered at %s", "GET "+path, register, mapped), func(src sourceTree) error { return join(src, classes) })
	}
	tree.witness("account-expansion/missing", accountFile, account, "", "stale", fmt.Sprintf("stale dashboard HTTP assignment %q in %s\nassignment at %s:%d", scan, dashboardClass, dashboardClass, lineOf(t, classes, scan+"\t2")), func(src sourceTree) error { return join(src, classes) })
	for _, count := range []int{1, 3, 91} {
		t.Run(fmt.Sprintf("site-count/%d", count), func(t *testing.T) {
			row := scan
			if count != 1 {
				row += "\t" + strconv.Itoa(count)
			}
			err := join(tree, editLine(t, classes, scan+"\t2", row))
			expectKind(t, "expanded site count", "site count", fmt.Sprintf("operation inventory: dashboard HTTP %q has 2 registration sites, %s says %d: %s, %s", scan, dashboardClass, count, register, mapped), err)
		})
	}
	const put = "case http.MethodPut:"
	for _, row := range []struct {
		leaf, replacement, detail string
		at                        Site
	}{
		{"method", "case http.MethodPatch:", "missing \"PUT\"", tree.cite(tree.function(registerFile, "prefsHandler"))},
		{"method/missing", "", "missing \"PUT\"", tree.cite(tree.function(registerFile, "prefsHandler"))},
		{"method/extra", "case http.MethodPut, http.MethodPatch:", "unexpected \"PATCH\"", tree.line(registerFile, put)},
		{"method/far", "case http.MethodPut, http.MethodConnect:", "unexpected \"CONNECT\"", tree.line(registerFile, put)},
	} {
		tree.witness(row.leaf, registerFile, put, row.replacement, "method coverage", "dashboard method coverage for /api/prefs "+row.detail+" at "+row.at.String(), methods)
	}
	const switchMessage = `"only GET and PUT are supported on /api/prefs"`
	const reply = `writeJSONError(w, http.StatusMethodNotAllowed, ` + switchMessage + `)`
	const switchAllow = `w.Header().Set("Allow", "GET, PUT")`
	const defaultClause = "default:\n\t\t\t" + switchAllow + "\n\t\t\t" + reply
	const dispatchEnd = defaultClause + "\n\t\t}"
	const writeNoContent = `w.WriteHeader(http.StatusNoContent)`
	const stringCall = `func() string { ` + writeNoContent + `; return `
	refusal := "unsupported dashboard method refusal at " + tree.line(registerFile, dispatch).String()
	for _, row := range []struct{ name, old, replacement string }{
		{"body", defaultClause, "default:\n\t\t\twriteJSON(w, map[string]any{})"},
		{"missing", defaultClause, ""},
		{"status", reply, strings.Replace(reply, "StatusMethodNotAllowed", "StatusOK", 1)},
		{"trailing", dispatchEnd, dispatchEnd + "\n\t\twriteJSON(w, nil)"},
		{"prefix", reply, "_ = r\n\t\t\t" + reply},
		{"switch-message", reply, strings.Replace(reply, switchMessage, stringCall+switchMessage+` }()`, 1)},
		{"setter-callee", switchAllow, strings.Replace(switchAllow, "w.Header().Set", "func(string, string) { "+writeNoContent+" }", 1)},
		{"allow-call", switchAllow, strings.Replace(switchAllow, `"GET, PUT"`, stringCall+`"GET, PUT" }()`, 1)},
	} {
		tree.witness("method-fallback/"+row.name, registerFile, row.old, row.replacement, "method shape", refusal, methods)
	}
	tree.witness("method-fallback/duplicate", registerFile, put, "default:", "method shape", refusal, func(src sourceTree) error {
		_, err := src.requestMethods(src.function(registerFile, "prefsHandler"))
		return err
	})
	const beforeDispatch = writeNoContent + "\n\t\t"
	const guard = "if r.Method != http.MethodGet {"
	const ifMessage = `"method not allowed"`
	const ifReply = `writeJSONError(w, http.StatusMethodNotAllowed, ` + ifMessage + `)`
	tree.witness("method-fallback/if-message", bodyFile, ifReply, strings.Replace(ifReply, ifMessage, stringCall+ifMessage+` }()`, 1),
		"method shape", "unsupported dashboard method use r.Method at "+tree.line(bodyFile, guard).String(), methods)
	tree.witness("method-fallback/switch-prefix", registerFile, dispatch, beforeDispatch+dispatch, "method shape", "unsupported dashboard method prefix at "+tree.line(registerFile, dispatch).String(), methods)
	tree.witness("method-fallback/if-prefix", bodyFile, guard, beforeDispatch+guard, "method shape", "unsupported dashboard method prefix at "+tree.line(bodyFile, guard).String(), methods)
	const anchor = "type Resource uint8"
	tree.witness("registration_site", readerFile, anchor, "func other(mux *http.ServeMux) { mux.Handle(\"GET /other\", nil) }\n"+anchor, "registration site", "unexpected dashboard HTTP registration at "+tree.line(readerFile, anchor).String(), func(src sourceTree) error { return join(src, classes) })
	const summaryRoute = `mux.Handle("GET /api/summary",`
	for _, row := range []struct{ leaf, file, old, change string }{
		{"file", readerFile, anchor, "func Register(mux *http.ServeMux) { mux.Handle(\"GET /other\", nil) }\n" + anchor},
		{"function", registerFile, "func Register(", "func other(mux *http.ServeMux) { mux.HandleFunc(\"GET /other\", nil) }\nfunc Register("},
		{"initializer", registerFile, "func Register(", "var addPanel = func(mux *http.ServeMux) { mux.HandleFunc(\"GET /api/panel\", themesHandler) }\nfunc Register("},
		{"nested-literal", registerFile, summaryRoute, "_ = func() { _ = func() { mux.HandleFunc(\"GET /other\", nil) } }\n\t" + summaryRoute},
		{"receiver", registerFile, summaryRoute, strings.Replace(summaryRoute, "mux.", "other.", 1)},
		{"arity", registerFile, summaryRoute, "mux.Handle(\"GET /other\", nil, nil)\n\t" + summaryRoute},
	} {
		tree.witness("registration_site/"+row.leaf, row.file, row.old, row.change, "registration site", "unexpected dashboard HTTP registration at "+tree.line(row.file, row.old).String(), func(src sourceTree) error { return join(src, classes) })
	}
	tree.witness("registration_site/nonliteral", registerFile, summaryRoute, "mux.Handle(pattern, nil)\n\t"+summaryRoute, "route shape", "dashboard handler expansion not recognized at "+tree.line(registerFile, summaryRoute).String(), func(src sourceTree) error { return join(src, classes) })
	at := tree.line(registerFile, summaryRoute)
	tree.witness("duplicate-route", registerFile, summaryRoute, "mux.Handle(\"GET /api/summary\", nil)\n\t"+summaryRoute, "ambiguous",
		fmt.Sprintf("ambiguous dashboard HTTP \"GET /api/summary\" at %s:%d\nfirst declared at %s", at.File, at.Line+1, at), func(src sourceTree) error { return join(src, classes) })
	tree.witness("nonliteral-account-path", accountFile, account, "ResourceAccountClientsScan: computedPath,", "route shape",
		"dashboard handler expansion not recognized for ResourceAccountClientsScan at "+mapped.String(), func(src sourceTree) error { return join(src, classes) })
	t.Run("unknown-projection", func(t *testing.T) {
		for _, surface := range []Surface{dashboardHTTP, dashboardReader} {
			_, err := dashboardClasses([]byte("# comment\n[Local status]\nGET /status\nResourceSelf\nReader/outside\n"), surface)
			expectKind(t, "assignment projection", "assignment key domain", "operation inventory: unknown dashboard assignment domain for \"Reader/outside\" at "+dashboardClass+":5", err)
		}
	})
	t.Run("literal_HTTP", func(t *testing.T) { literalBindings(t, dashboardHTTP, "GET /status", "ANY /", register) })
	t.Run("literal_Reader", func(t *testing.T) { literalBindings(t, dashboardReader, "ResourceSelf", "Reader.StoreTheme", register) })
	const fallback = "mux.Handle(\"/\","
	tree.witness("duplicate-methodless-route", registerFile, fallback, "mux.Handle(\"/\", nil)\n\t"+fallback, "ambiguous",
		fmt.Sprintf("ambiguous dashboard HTTP %q at %s\nfirst declared at %s", "ANY /",
			Site{File: registerFile, Line: tree.line(registerFile, fallback).Line + 1}, tree.line(registerFile, fallback)),
		func(src sourceTree) error { return join(src, classes) })
	tree.witness("reserved_method", registerFile, fallback, "mux.Handle(\"ANY /\",", "reserved method", "dashboard HTTP route declares the reserved method \"ANY\" at "+tree.line(registerFile, fallback).String(), func(src sourceTree) error { return join(src, classes) })
	tree.witness("separator_in_path", registerFile, fallback, "mux.Handle(\"GET /with space\",", "route shape", "dashboard HTTP malformed pattern \"GET /with space\" at "+tree.line(registerFile, fallback).String(), func(src sourceTree) error { return join(src, classes) })
}
