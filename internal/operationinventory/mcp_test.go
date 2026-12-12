package operationinventory

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/routeinventory"
)

func TestStandaloneMCPOperations(t *testing.T) {
	t.Run("lifecycle", func(t *testing.T) {
		root, err := routeinventory.RepoRoot()
		if err != nil {
			t.Fatal(err)
		}
		files, err := ReadMCPSources(root)
		if err != nil {
			t.Fatal(err)
		}
		path := "cmd/witself/mcp_memory.go"
		data := bytes.ReplaceAll(files[path], []byte("\r\n"), []byte("\n"))
		invocation := regexp.MustCompile(`(?m)^\s*registerMemoryLifecycleMCPTool\(server, runtimeName, backend, "restore",\n[^\n]*\)\n`).Find(data)
		if len(invocation) == 0 {
			t.Fatal("restore invocation unavailable")
		}
		for _, tc := range []struct{ name, action string }{
			{"exact", "restore"}, {"missing", ""}, {"extra", "retry"}, {"far", "unrelated.lifecycle.operation"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				edited := maps.Clone(files)
				replacement := invocation
				switch tc.name {
				case "missing":
					replacement = nil
				case "extra", "far":
					replacement = bytes.Join([][]byte{invocation, bytes.Replace(invocation, []byte(`"restore"`), []byte(fmt.Sprintf("%q", tc.action)), 1)}, nil)
				}
				edited[path] = bytes.Replace(data, invocation, replacement, 1)
				got, err := DiscoverMCP(edited)
				registrar := mcpSourceLine(t, edited[path], "func "+mcpLifecycleRegistrar+"(")
				switch tc.name {
				case "exact":
					if err != nil {
						t.Fatal(err)
					}
					for _, action := range []string{"forget", "restore", "reactivate"} {
						key := "witself.memory." + action
						origin := mcpSourceLine(t, data, fmt.Sprintf(`%s(server, runtimeName, backend, %q,`, mcpLifecycleRegistrar, action))
						registration := mcpSourceLine(t, data, `mcpToolName(runtimeName, "witself.memory."+action)`)
						if !slices.Contains(got.NameSources[key], Site{File: path, Line: origin}) ||
							!slices.ContainsFunc(got.Operations, func(op Operation) bool {
								return op.Key == key && slices.Contains(op.Sites, Site{File: path, Line: registration})
							}) {
							t.Errorf("MCP lifecycle provenance for %q lacks its registration or invocation", key)
						}
					}
				case "missing":
					expectKind(t, "MCP lifecycle assertion", "missing lifecycle action",
						fmt.Sprintf("operation inventory: MCP lifecycle missing action %q for registrar at %s:%d", "restore", path, registrar), err)
				default:
					origin := mcpSourceLine(t, edited[path], fmt.Sprintf(`%s(server, runtimeName, backend, %q,`, mcpLifecycleRegistrar, tc.action))
					expectKind(t, "MCP lifecycle assertion", "unexpected lifecycle action",
						fmt.Sprintf("operation inventory: MCP lifecycle unexpected action %q at %s:%d\nregistrar at %s:%d", tc.action, path, origin, path, registrar), err)
				}
			})
		}
	})
}

func mcpSourceLine(t *testing.T, data []byte, fragment string) int {
	t.Helper()
	at := bytes.Index(data, []byte(fragment))
	if at < 0 {
		t.Fatalf("missing MCP source fragment %q", fragment)
	}
	return 1 + bytes.Count(data[:at], []byte("\n"))
}

func TestStandaloneMCPBindings(t *testing.T) {
	status := Clause{Family: "Local status", Disposition: "Local", Line: 12}
	history := Clause{Family: "History", Disposition: "Hosted", Line: 13}
	policy := Policy{Clauses: []Clause{status, history}}
	const classes = "# owner-question U01 — Review local scope\r\n\r\n[History]\r\nwitself.example.history\r\n" +
		"[owner-question U01]\r\nwitself.example.review\r\n# Status is registered twice.\r\n[Local status]\r\nwitself.example.status\t2\r\n"
	const path = "cmd/witself/example.go"
	ops := []Operation{
		{Key: "witself.example.status", Sites: []Site{{File: path, Line: 3}, {File: path, Line: 4}}},
		{Key: "witself.example.history", Sites: []Site{{File: path, Line: 5}}},
		{Key: "witself.example.review", Sites: []Site{{File: path, Line: 6}}},
	}
	result, err := Join(MCP, ops, policy, "example.classes", []byte(classes))
	if err != nil {
		t.Fatal(err)
	}
	checkBindings(t, len(ops), result, map[string]binding{
		"witself.example.status": {clause: status}, "witself.example.history": {clause: history},
		"witself.example.review": {question: "U01"},
	})
}

func TestStandaloneMCPComputed(t *testing.T) {
	t.Run("two-fields", func(t *testing.T) {
		const path = "cmd/witself/lifecycle.go"
		const program = `package main
func register() {
	registerMemoryLifecycleMCPTool(server, runtimeName, backend, "forget", handler)
	registerMemoryLifecycleMCPTool(server, runtimeName, backend, "restore", handler)
	registerMemoryLifecycleMCPTool(server, runtimeName, backend, "reactivate", handler)
}
func registerMemoryLifecycleMCPTool() {
	mcp.AddTool(server, &mcp.Tool{Name: mcpToolName(runtimeName, "witself.memory."+action)}, handler)
	mcp.AddTool(server, &mcp.Tool{Name: mcpToolName(runtimeName, "witself.memory."+action)}, handler)
}
`
		got, err := DiscoverMCP(map[string][]byte{path: []byte(program)})
		if err != nil {
			t.Fatal(err)
		}
		byKey := make(map[string][]Site)
		for _, op := range got.Operations {
			byKey[op.Key] = op.Sites
		}
		sites := []Site{{File: path, Line: 8}, {File: path, Line: 9}}
		for _, action := range []struct {
			key  string
			line int
		}{
			{"witself.memory.forget", 3},
			{"witself.memory.restore", 4},
			{"witself.memory.reactivate", 5},
		} {
			if !slices.Equal(byKey[action.key], sites) {
				t.Errorf("MCP physical computed sites for %q: got %v, want %v", action.key, byKey[action.key], sites)
			}
			cites := []Site{{File: path, Line: action.line}}
			if !slices.Equal(got.NameSources[action.key], cites) {
				t.Errorf("MCP physical computed invocation for %q: got %v, want %v", action.key, got.NameSources[action.key], cites)
			}
		}
	})

	root, err := routeinventory.RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	files, err := ReadMCPSources(root)
	if err != nil {
		t.Fatal(err)
	}
	const path = "cmd/witself/mcp_memory.go"
	const expression = `mcpToolName(runtimeName, "witself.memory."+action)`
	const duplicate = `registerMemoryLifecycleMCPTool(server, runtimeName, backend, "restore", "duplicate")`
	data := files[path]
	registration := Site{File: path, Line: mcpSourceLine(t, data, expression)}
	actions := []struct{ key, invocation string }{
		{"witself.memory.forget", `registerMemoryLifecycleMCPTool(server, runtimeName, backend, "forget",`},
		{"witself.memory.restore", `registerMemoryLifecycleMCPTool(server, runtimeName, backend, "restore",`},
		{"witself.memory.reactivate", `registerMemoryLifecycleMCPTool(server, runtimeName, backend, "reactivate",`},
	}
	for _, tc := range []struct{ name, replacement, message string }{
		{name: "exact"},
		{"prefix", `mcpToolName(runtimeName, "witself.history."+action)`, "unsupported MCP name"},
		{"operand", `mcpToolName(runtimeName, "witself.memory."+description)`, "unsupported MCP name"},
		{"absent", `mcpToolName(runtimeName, "witself.example.show")`, "missing computed MCP lifecycle registration"},
		{name: "duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edited := maps.Clone(files)
			// A second invocation of the same action contributes another site at the same name field.
			switch tc.name {
			case "prefix", "operand", "absent":
				edited[path] = bytes.Replace(data, []byte(expression), []byte(tc.replacement), 1)
			case "duplicate":
				edited[path] = bytes.Join([][]byte{data, []byte("\nfunc registerAgain() {\n" + duplicate + "\n}\n")}, nil)
			}
			got, err := DiscoverMCP(edited)
			switch tc.name {
			case "prefix", "operand":
				expectKind(t, "MCP computed expression assertion", "MCP source shape",
					fmt.Sprintf("operation inventory: %s at %s:%d", tc.message, path, registration.Line), err)
				return
			case "absent":
				expectKind(t, "MCP computed presence assertion", "MCP source shape", "operation inventory: "+tc.message, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			byKey := make(map[string]Operation)
			for _, op := range got.Operations {
				byKey[op.Key] = op
			}
			var operations []Operation
			for _, action := range actions {
				sites := []Site{registration}
				cites := []Site{{File: path, Line: mcpSourceLine(t, data, action.invocation)}}
				if tc.name == "duplicate" && action.key == "witself.memory.restore" {
					sites = append(sites, registration)
					cites = append(cites, Site{File: path, Line: mcpSourceLine(t, edited[path], duplicate)})
				}
				op := byKey[action.key]
				if !slices.Equal(op.Sites, sites) {
					t.Fatalf("MCP computed sites for %q: got %v, want %v", action.key, op.Sites, sites)
				}
				operations = append(operations, op)
				if !slices.Equal(got.NameSources[action.key], cites) {
					t.Fatalf("MCP computed invocation cites for %q: got %v, want %v", action.key, got.NameSources[action.key], cites)
				}
			}
			if tc.name == "duplicate" {
				const classes = "[Memory]\nwitself.memory.forget\nwitself.memory.restore\nwitself.memory.reactivate\n"
				const assignment = "example.classes"
				policy := Policy{Clauses: []Clause{{Family: "Memory"}}}
				_, err := Join(MCP, operations, policy, assignment, []byte(classes))
				cite := fmt.Sprintf("%s:%d", registration.File, registration.Line)
				expectKind(t, "MCP duplicate computed site count assertion", "site count",
					fmt.Sprintf("operation inventory: MCP %q has 2 registration sites, %s says 1: %s, %s", "witself.memory.restore", assignment, cite, cite), err)
				declared := strings.Replace(classes, "witself.memory.restore\n", "witself.memory.restore\t2\n", 1)
				if _, err := Join(MCP, operations, policy, assignment, []byte(declared)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStandaloneMCPRegistrationSites(t *testing.T) {
	const path = "cmd/witself/mcp_example.go"
	const key = "witself.example.show"
	const family = "Local status"
	const direct = `mcp.AddTool(server, &mcp.Tool{Name: mcpToolName(runtimeName, "witself.example.show")}, handler)`
	const bound = `mcp.AddTool(server, &mcp.Tool{Name: name}, handler)`
	data := []byte("package main\nfunc register() {\n" + direct + "\n" +
		`name := mcpToolName(runtimeName, "witself.example.show")` + "\n" + bound + "\n}\n")
	scan := mcpScan{sites: make(map[string][]Site), sources: make(map[string][]Site)}
	if err := scan.file(path, data); err != nil {
		t.Fatal(err)
	}
	t.Run("binding-provenance", func(t *testing.T) {
		if !slices.Equal(scan.sources[key], []Site{{File: path, Line: 4}}) {
			t.Fatalf("MCP binding cite = %v, want %s:4", scan.sources[key], path)
		}
	})
	ops := []Operation{{Key: key, Sites: scan.sites[key]}}
	clause := Clause{Family: family, Line: 3}
	policy := Policy{Clauses: []Clause{clause}}
	for _, tc := range []struct {
		name, suffix string
		count        int
	}{{"exact", "\t2", 2}, {"fewer", "", 1}, {"more", "\t3", 3}, {"far", "\t97", 97}} {
		t.Run(tc.name, func(t *testing.T) {
			classes := []byte("[" + family + "]\n" + key + tc.suffix + "\n")
			got, err := Join(MCP, ops, policy, "mcp.classes", classes)
			if tc.name == "exact" {
				if err != nil || len(got) != 1 || got[0].Clause != clause || got[0].Key != key ||
					!slices.Equal(got[0].Sites, []Site{{File: path, Line: 3}, {File: path, Line: 5}}) {
					t.Fatalf("MCP registration sites and clause assertion: got %+v, error %v", got, err)
				}
				return
			}
			expectKind(t, "MCP registration site count assertion", "site count",
				fmt.Sprintf("operation inventory: MCP %q has 2 registration sites, mcp.classes says %d: %s:3, %s:5", key, tc.count, path, path), err)
		})
	}
}

func TestStandaloneMCPSourceShapes(t *testing.T) {
	const path = "cmd/witself/mcp_example.go"
	const direct = `mcp.AddTool(server, &mcp.Tool{Name: mcpToolName(runtimeName, "witself.example.show")}, handler)`
	for _, tc := range []struct{ name, call, shape string }{
		{"method", `server.AddTool(&mcp.Tool{}, handler)`, "registration call"},
		{"generic", `mcp.AddTool[Input, Output](server, tool, handler)`, "registration call"},
		{"generic-single", `mcp.AddTool[Input](server, tool, handler)`, "registration call"},
		{"wrapped-call", `(mcp.AddTool[Input, Output])(server, tool, handler)`, "registration call"},
		{"registration-short", `mcp.AddTool(server)`, "registration"},
		{"registration-indirect", `mcp.AddTool(server, tool, handler)`, "registration"},
		{"registration-address", `mcp.AddTool(server, &tool, handler)`, "registration"},
		{"registration-no-name", `mcp.AddTool(server, &mcp.Tool{Description: "example"}, handler)`, "registration"},
		{"registration-unkeyed", `mcp.AddTool(server, &mcp.Tool{example}, handler)`, "registration"},
		{"unbound", `mcp.AddTool(server, &mcp.Tool{Name: name}, handler)`, "name binding"},
		{"binding-var", `var name = example; mcp.AddTool(server, &mcp.Tool{Name: name}, handler)`, "name binding"},
		{"binding-left-more", `name, other := example; mcp.AddTool(server, &mcp.Tool{Name: name}, handler)`, "name binding"},
		{"binding-left-far", `name, b, c, d := example; mcp.AddTool(server, &mcp.Tool{Name: name}, handler)`, "name binding"},
		{"binding-right-more", `name := example, other; mcp.AddTool(server, &mcp.Tool{Name: name}, handler)`, "name binding"},
		{"binding-right-far", `name := a, b, c, d; mcp.AddTool(server, &mcp.Tool{Name: name}, handler)`, "name binding"},
		{"expression", `mcp.AddTool(server, &mcp.Tool{Name: left + right}, handler)`, "name"},
		{"converter", strings.Replace(direct, "mcpToolName", "otherName", 1), "name"},
		{"short-converter", strings.Replace(direct, "runtimeName, ", "", 1), "name"},
		{"long-converter", strings.Replace(direct, `"witself.example.show")`, `"witself.example.show", extra)`, 1), "name"},
		{"far-converter", strings.Replace(direct, `"witself.example.show")`, `"witself.example.show", a, b, c)`, 1), "name"},
		{"literal-kind", strings.Replace(direct, `"witself.example.show"`, "'x'", 1), "name"},
		{"computed-outside", strings.Replace(direct, `"witself.example.show"`, `"witself.memory."+action`, 1), "name"},
		{"invocation-short", mcpLifecycleRegistrar + "(server, runtimeName, backend)", "lifecycle invocation"},
		{"invocation-indirect", mcpLifecycleRegistrar + "(server, runtimeName, backend, action)", "lifecycle invocation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte("package main\nfunc register() {\n" + tc.call + "\n}\n")
			scan := mcpScan{sites: make(map[string][]Site), sources: make(map[string][]Site), actions: make(map[string][]Site)}
			expectKind(t, "MCP source shape assertion", "MCP source shape",
				fmt.Sprintf("operation inventory: unsupported MCP %s at %s:3", tc.shape, path), scan.file(path, data))
		})
	}
}
