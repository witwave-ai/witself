package operationinventory

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

// MCP identifies the canonical names of MCP tool registrations.
const MCP Surface = "MCP"

const mcpLifecycleRegistrar = "registerMemoryLifecycleMCPTool"

// MCPRegistrations contains physical registration sites and the local bindings
// or action invocations that explain the registered names.
type MCPRegistrations struct {
	Operations  []Operation
	NameSources map[string][]Site
}

// ReadMCPSources reads the CLI Go sources, with repository-relative names.
func ReadMCPSources(root string) (map[string][]byte, error) {
	tree := os.DirFS(root)
	paths, err := fs.Glob(tree, "cmd/witself/*.go")
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		data, err := fs.ReadFile(tree, path)
		if err != nil {
			return nil, err
		}
		files[path] = data
	}
	return files, nil
}

// DiscoverMCP extracts the canonical tool keys from the CLI registrars.
func DiscoverMCP(files map[string][]byte) (MCPRegistrations, error) {
	scan := mcpScan{sites: make(map[string][]Site), sources: make(map[string][]Site), actions: make(map[string][]Site)}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if err := scan.file(path, files[path]); err != nil {
			return MCPRegistrations{}, err
		}
	}
	if err := scan.lifecycle(); err != nil {
		return MCPRegistrations{}, err
	}
	result := MCPRegistrations{NameSources: scan.sources}
	for _, key := range slices.Sorted(maps.Keys(scan.sites)) {
		result.Operations = append(result.Operations, Operation{Key: key, Sites: scan.sites[key]})
	}
	return result, nil
}

type mcpScan struct {
	sites, sources, actions map[string][]Site
	registrar               Site
	computed                []Site
}

func (s *mcpScan) file(path string, data []byte) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, data, 0)
	if err != nil {
		return err
	}
	at := func(node ast.Node) Site {
		return Site{File: path, Line: fset.PositionFor(node.Pos(), false).Line}
	}
	for _, declaration := range file.Decls {
		function, _ := declaration.(*ast.FuncDecl)
		lifecycle := function != nil && function.Name.Name == mcpLifecycleRegistrar
		if lifecycle {
			s.registrar = at(function)
		}
		var refusal error
		ast.PreorderStack(declaration, nil, func(node ast.Node, parents []ast.Node) bool {
			if refusal != nil {
				return false
			}
			switch expr := node.(type) {
			case *ast.SelectorExpr:
				if expr.Sel.Name == "AddTool" {
					refusal = s.registrationUse(at, expr, parents, lifecycle)
				}
			case *ast.CallExpr:
				if types.ExprString(expr.Fun) != mcpLifecycleRegistrar {
					break
				}
				if len(expr.Args) < 4 {
					refusal = mcpShapeError("lifecycle invocation", at(expr))
					break
				}
				action, ok := mcpString(expr.Args[3])
				if !ok {
					refusal = mcpShapeError("lifecycle invocation", at(expr))
					break
				}
				s.actions[action] = append(s.actions[action], at(expr))
			}
			return refusal == nil
		})
		if refusal != nil {
			return refusal
		}
	}
	return nil
}

func (s *mcpScan) registrationUse(at func(ast.Node) Site, selector *ast.SelectorExpr, parents []ast.Node, lifecycle bool) error {
	use := ast.Expr(selector)
	for _, parent := range slices.Backward(parents) {
		switch expr := parent.(type) {
		case *ast.CallExpr:
			if expr.Fun == use {
				if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "mcp" && use == selector {
					return s.registration(at, expr, lifecycle)
				}
				return mcpShapeError("registration call", at(expr))
			}
		case *ast.ParenExpr:
			use = expr
			continue
		case *ast.IndexExpr:
			if expr.X == use {
				use = expr
				continue
			}
		case *ast.IndexListExpr:
			if expr.X == use {
				use = expr
				continue
			}
		}
		break
	}
	return mcpShapeError("registration value use", at(selector))
}

func (s *mcpScan) registration(at func(ast.Node) Site, call *ast.CallExpr, lifecycle bool) error {
	field := mcpNameField(call)
	if field == nil {
		return mcpShapeError("registration", at(call))
	}
	site := at(field)
	name := field.Value
	var sources []Site
	if id, ok := name.(*ast.Ident); ok {
		// The parser resolves the identifier in its lexical scope.
		var binding *ast.AssignStmt
		if id.Obj != nil {
			binding, _ = id.Obj.Decl.(*ast.AssignStmt)
		}
		if binding == nil || len(binding.Lhs) != 1 || len(binding.Rhs) != 1 {
			return mcpShapeError("name binding", site)
		}
		name = binding.Rhs[0]
		sources = append(sources, at(binding))
	}
	wire, ok := name.(*ast.CallExpr)
	if !ok || types.ExprString(wire.Fun) != "mcpToolName" || len(wire.Args) != 2 {
		return mcpShapeError("name", site)
	}
	key, ok := mcpString(wire.Args[1])
	if !ok {
		if !lifecycle || types.ExprString(wire.Args[1]) != `"witself.memory." + action` {
			return mcpShapeError("name", site)
		}
		s.computed = append(s.computed, site)
		return nil
	}
	s.sites[key] = append(s.sites[key], site)
	s.sources[key] = append(s.sources[key], sources...)
	return nil
}

func mcpString(expr ast.Expr) (string, bool) {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return value, err == nil
}

func mcpNameField(call *ast.CallExpr) *ast.KeyValueExpr {
	if len(call.Args) < 2 {
		return nil
	}
	address, ok := call.Args[1].(*ast.UnaryExpr)
	if !ok {
		return nil
	}
	tool, ok := address.X.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	for _, field := range tool.Elts {
		if entry, ok := field.(*ast.KeyValueExpr); ok && types.ExprString(entry.Key) == "Name" {
			return entry
		}
	}
	return nil
}

func (s *mcpScan) lifecycle() error {
	if len(s.computed) == 0 {
		return fatal("MCP source shape", "missing computed MCP lifecycle registration")
	}
	for _, action := range []string{"forget", "restore", "reactivate"} {
		if len(s.actions[action]) == 0 {
			return fatal("missing lifecycle action", "MCP lifecycle missing action %q for registrar at %s:%d", action, s.registrar.File, s.registrar.Line)
		}
	}
	for _, action := range slices.Sorted(maps.Keys(s.actions)) {
		switch action {
		case "forget", "restore", "reactivate":
			key := "witself.memory." + action
			for _, invocation := range s.actions[action] {
				s.sites[key] = append(s.sites[key], s.computed...)
				s.sources[key] = append(s.sources[key], invocation)
			}
		default:
			site := s.actions[action][0]
			return fatal("unexpected lifecycle action", "MCP lifecycle unexpected action %q at %s:%d\nregistrar at %s:%d", action, site.File, site.Line, s.registrar.File, s.registrar.Line)
		}
	}
	return nil
}

func mcpShapeError(shape string, site Site) error {
	return fatal("MCP source shape", "unsupported MCP %s at %s:%d", shape, site.File, site.Line)
}
