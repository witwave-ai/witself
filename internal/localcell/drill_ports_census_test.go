package localcell

import (
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
)

const drillPortsFile = "drill_ports.go"

func drillPortsNode(node ast.Node) string {
	var printed strings.Builder
	_ = printer.Fprint(&printed, token.NewFileSet(), node)
	return strings.Join(strings.Fields(printed.String()), " ")
}

func drillPortsCensus(source string) []string {
	var parses sourceParses
	defer parses.close()
	file, err := parses.parse(drillPortsFile, source, 0)
	if err != nil {
		return []string{"ports_parse"}
	}
	wantCalls := map[string][]string{
		"(*drillPortGuard).release": {"listener.Close()"},
		"listenDrillCandidate":      {`config.Listen(ctx, "tcp4", addr(0))`, "addr(0)"},
		"allocateDrillPort": {
			"candidate.release()", "drillCopyContextResult(ctx)", "guard.release()", "dispose()", "make(map[int]bool)", "live.all()", "kept.all()",
			"drillCopyContextResult(ctx)", "source(ctx)", "append(held, candidate)", `drillStartupRefusal(ctx, "endpoint_unavailable")`,
			`drillStartupRefusal(ctx, "endpoint_unproved")`, "listener.Addr()", `drillStartupRefusal(ctx, "endpoint_unproved")`,
			"tuple.AddrPort()", "candidate.endpoint.Addr()", "netip.AddrFrom4([4]byte{127, 0, 0, 1})",
			`drillStartupRefusal(ctx, "endpoint_unproved")`, `drillStartupRefusal(ctx, "endpoint_unavailable")`,
		},
		"drillCheckEndpoint": {
			"o.endpoint.Addr()", "netip.AddrFrom4([4]byte{127, 0, 0, 1})", "o.endpoint.Port()", "o.endpoint.Port()",
			"o.listenerEndpoint.Addr()", "o.endpoint.Addr()", "o.listenerEndpoint.Port()", "o.endpoint.Port()",
		},
	}
	var exactImports, imports, exactGuards, guards, unexpected int
	seen := map[string]bool{}
	failures := map[string]bool{}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			switch decl.Tok {
			case token.IMPORT:
				imports++
				if drillPortsNode(decl) == `import ( "context" "net" "net/netip" )` {
					exactImports++
				}
			case token.TYPE:
				guards++
				if drillPortsNode(decl) == "type drillPortGuard struct { endpoint netip.AddrPort listener net.Listener }" {
					exactGuards++
				}
			default:
				unexpected++
			}
		case *ast.FuncDecl:
			owner := decl.Name.Name
			if decl.Recv != nil && len(decl.Recv.List) == 1 {
				owner = "(" + types.ExprString(decl.Recv.List[0].Type) + ")." + owner
			}
			want, known := wantCalls[owner]
			if !known || seen[owner] || decl.Body == nil {
				unexpected++
				continue
			}
			seen[owner] = true
			var calls []string
			for node := range ast.Preorder(decl.Body) {
				if call, ok := node.(*ast.CallExpr); ok {
					calls = append(calls, drillPortsNode(call))
				}
			}
			body := decl.Body.List
			failures["ports_calls:"+owner] = !slices.Equal(calls, want) ||
				owner == "listenDrillCandidate" && (len(body) != 2 || drillPortsNode(body[0]) != "var config net.ListenConfig")
		}
	}
	failures["ports_imports"] = imports != 1 || exactImports != 1
	failures["ports_guard"] = guards != 1 || exactGuards != 1
	failures["ports_declarations"] = unexpected != 0 || len(seen) != len(wantCalls) || file.Name.Name != "localcell"
	// The file's entry in the transfer grants pins its two context reads. The same entry would let the file
	// name the copy family's state and refusal types: it names neither, its refusals are the startup family's.
	for node := range ast.Preorder(file) {
		if id, ok := node.(*ast.Ident); ok && (id.Name == "drillCopyState" || id.Name == "drillCopyError") {
			failures["ports_names"] = true
		}
	}
	var result []string
	for key, failed := range failures {
		if failed {
			result = append(result, key)
		}
	}
	slices.Sort(result)
	return result
}

func drillPortsUncalled(sources map[string]string) []string {
	var parses sourceParses
	defer parses.close()
	var failures []string
	for name, source := range sources {
		if name == drillPortsFile {
			continue
		}
		file, err := parses.parse(name, source, 0)
		if err != nil {
			failures = append(failures, "port darkness source does not parse")
			continue
		}
		allowed := map[ast.Node]bool{}
		if name == drillPublishFile {
			allowed = drillPublishPins(file, map[string]bool{})
			if object := file.Scope.Lookup("drillStartupHandoff"); object != nil {
				if structure, ok := object.Decl.(*ast.TypeSpec).Type.(*ast.StructType); ok {
					for _, field := range structure.Fields.List {
						if len(field.Names) == 1 && field.Names[0].Name == "guard" && types.ExprString(field.Type) == "*drillPortGuard" {
							allowed[field.Type.(*ast.StarExpr).X] = true
							break
						}
					}
				}
			}
		}
		for node := range ast.Preorder(file) {
			if id, ok := node.(*ast.Ident); ok && !allowed[id] {
				switch id.Name {
				case "allocateDrillPort":
					failures = append(failures, "port allocator has an outside reference")
				case "listenDrillCandidate":
					failures = append(failures, "port bind has an outside reference")
				case "drillPortGuard":
					failures = append(failures, "port guard has an outside reference")
				case "drillCheckEndpoint":
					failures = append(failures, "endpoint check has an outside reference")
				case "ListenConfig":
					failures = append(failures, "socket configuration has an outside reference")
				}
			}
		}
	}
	slices.Sort(failures)
	return failures
}

func testDrillPortsUncalled(t *testing.T) {
	t.Run("ports_uncalled", func(t *testing.T) {
		sources := admissionReadSources(t)
		drillAssert(t, len(drillPortsUncalled(sources)) == 0, "port declarations escaped their file")
		for _, row := range []struct{ name, plant, want string }{
			{"allocator", "func planted() { allocateDrillPort(nil, Ports{}, Ports{}, nil) }", "port allocator has an outside reference"},
			{"bind", "func planted() { listenDrillCandidate(nil) }", "port bind has an outside reference"},
			{"guard", "var planted *drillPortGuard", "port guard has an outside reference"},
			{"check", "var planted = drillCheckEndpoint", "endpoint check has an outside reference"},
			{"socket", "import \"net\"; var planted net.ListenConfig", "socket configuration has an outside reference"},
			{"parse", "var )", "port darkness source does not parse"},
		} {
			t.Run(row.name, func(t *testing.T) {
				fixture := maps.Clone(sources)
				fixture["planted.go"] = "package localcell\n" + row.plant
				drillAssert(t, slices.Equal(drillPortsUncalled(fixture), []string{row.want}), row.want)
			})
		}
	})
}

func TestDrillPortsSourceCensus(t *testing.T) {
	source := strings.ReplaceAll(admissionReadSources(t)[drillPortsFile], "\r\n", "\n")
	for _, ending := range []string{"\n", "\r\n"} {
		if failures := drillPortsCensus(strings.ReplaceAll(source, "\n", ending)); len(failures) != 0 {
			t.Fatalf("port operation census differed: %v", failures)
		}
	}
	for _, row := range []struct{ name, old, new, want string }{
		{"syntax", "package localcell", "package )", "ports_parse"},
		{"import", `"net/netip"`, `alias "net/netip"`, "ports_imports"},
		{"guard", "listener net.Listener", "listener net.Conn", "ports_guard"},
		{"global", "type drillPortGuard", "var planted int\n\ntype drillPortGuard", "ports_declarations"},
		{"missing_function", "func drillCheckEndpoint", "func planted", "ports_declarations"},
		{"close", "listener.Close()", "listener.Addr()", "ports_calls:(*drillPortGuard).release"},
		{"listen", `config.Listen(ctx, "tcp4", addr(0))`, `config.Listen(ctx, "tcp", addr(0))`, "ports_calls:listenDrillCandidate"},
		{"options", "var config net.ListenConfig", "var config net.ListenConfig\n\tconfig.Control = nil", "ports_calls:listenDrillCandidate"},
		{"candidate_order", "range live.all() {\n\t\texcluded[port] = true\n\t}\n\tfor _, port := range kept.all()", "range kept.all() {\n\t\texcluded[port] = true\n\t}\n\tfor _, port := range live.all()", "ports_calls:allocateDrillPort"},
		{"copy_refusal", "unproved := drillStartupError", "unproved := drillCopyError", "ports_names"},
		{"copy_state", "type drillPortGuard", "var planted *drillCopyState\n\ntype drillPortGuard", "ports_declarations ports_names"},
		{"pure", "unproved := drillStartupError", "o.endpoint.Port()\n\tunproved := drillStartupError", "ports_calls:drillCheckEndpoint"},
	} {
		t.Run(row.name, func(t *testing.T) {
			drillAssert(t, strings.Count(source, row.old) == 1, "port census fixture site changed")
			fixture := strings.Replace(source, row.old, row.new, 1)
			for _, ending := range []string{"\n", "\r\n"} {
				if failures := drillPortsCensus(strings.ReplaceAll(fixture, "\n", ending)); !slices.Equal(failures, strings.Fields(row.want)) {
					t.Fatalf("planted port census change escaped: want %s, got %v", row.want, failures)
				}
			}
		})
	}
}
