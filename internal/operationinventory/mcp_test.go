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
	if !slices.Equal(scan.sources[key], []Site{{File: path, Line: 4}}) {
		t.Fatalf("MCP binding cite = %v, want %s:4", scan.sources[key], path)
	}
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
