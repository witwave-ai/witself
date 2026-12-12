package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/scanner"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/witwave-ai/witself/internal/operationinventory"
	"github.com/witwave-ai/witself/internal/routeinventory"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

const (
	mcpClassesPath = "internal/operationinventory/testdata/mcp.classes"
	mcpSelfKey     = "witself.self.show"
	mcpApplyKey    = "witself.memory.curation.apply"
)

func TestStandaloneMCPOperations(t *testing.T) {
	root, err := routeinventory.RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	matrix := make(map[string]string)
	for _, row := range mcpToolMatrixRows() {
		matrix[row.Tool] = row.Tool
	}
	live := make(map[string]map[mcpServerOptions]map[string]bool)
	visits := make(map[mcpEnumerationVisit]int)
	listings := func(t *testing.T, runtime string) map[mcpServerOptions]map[string]bool {
		t.Helper()
		if live[runtime] == nil {
			live[runtime], _ = mcpToolMatrixProfiles(t, runtime, func(runtime string, opts mcpServerOptions) {
				visits[mcpEnumerationVisit{runtime, opts}]++
			})
		}
		return live[runtime]
	}
	t.Run("healthy", func(t *testing.T) {
		t.Run("source", func(t *testing.T) {
			source := mcpInventorySource(t, mcpInventoryRead(t, root))
			if err := mcpCensusCompare("canonical", "source against route matrix", "unexpected", mcpSourceNames(source), matrix); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("join", func(t *testing.T) {
			source := mcpInventorySource(t, mcpInventoryRead(t, root))
			policy, classes := mcpInventoryPolicy(t, root)
			mcpInventoryJoin(t, source, policy, classes)
		})
		t.Run("profile", func(t *testing.T) {
			actual := listings(t, "")
			mcpRequireEnumerationVisits(t, visits, "")
			for _, opts := range mcpExpectedOptions() {
				if err := mcpProfileCompare(opts, mcpProfileMembers(matrix, opts), mcpListedNames(actual[opts])); err != nil {
					t.Error(err)
				}
			}
		})
		t.Run("wire", func(t *testing.T) {
			enumerated := mcpEnumerateRuntimes(t, listings)
			mcpRequireEnumerationVisits(t, visits, "", "antigravity", "grok-build")
			if err := mcpEnumerationCompare(enumerated); err != nil {
				t.Fatal(err)
			}
			for _, runtime := range slices.Sorted(maps.Keys(enumerated)) {
				actual := enumerated[runtime]
				for _, opts := range mcpExpectedOptions() {
					expected := mcpWireNames(t, runtime, mcpProfileMembers(matrix, opts))
					if err := mcpWireCompare(runtime, opts, expected, mcpListedNames(actual[opts])); err != nil {
						t.Error(err)
					}
				}
			}
		})
	})
	t.Run("grok-spellings", func(t *testing.T) {
		const runtime = "grok-build"
		opts := mcpServerOptions{Profile: "full"}
		projected := mcpWireNames(t, runtime, matrix)
		want := make(map[string]string)
		for _, canonical := range slices.Sorted(maps.Keys(matrix)) {
			wire := strings.ReplaceAll(canonical, ".", "_")
			want[wire] = canonical
			if projected[wire] != canonical {
				t.Errorf("MCP Grok spelling assertion for %q: %q maps to %q", canonical, wire, projected[wire])
			}
		}
		if err := mcpWireCompare(runtime, opts, want, mcpListedNames(listings(t, runtime)[opts])); err != nil {
			t.Errorf("MCP Grok published spelling assertion: %v", err)
		}
	})
	t.Run("indirect-name", func(t *testing.T) {
		t.Run("bound", func(t *testing.T) {
			files := mcpInventoryRead(t, root)
			cite := mcpSelfRegistration(t, files)
			path := "cmd/witself/mcp.go"
			files[path] = bytes.Replace(files[path], []byte(`mcpToolName(runtimeName, "witself.self.show")`),
				[]byte(`mcpToolName(runtimeName, "witself.self.inspect")`), 1)
			names := mcpSourceNames(mcpInventorySource(t, files))
			mcpCensusRequire(t, "canonical", fmt.Sprintf("operation inventory: MCP source against route matrix: missing [%q]; unexpected [%q]",
				mcpSelfKey, "witself.self.inspect at "+cite),
				mcpCensusCompare("canonical", "source against route matrix", "unexpected", names, matrix))
		})
		mcpCensusWitnesses(t, "canonical", "source against route matrix", mcpSelfKey, "witself.self.inspect", "witself.far.different",
			func(t *testing.T) (map[string]string, map[string]string) {
				return mcpSourceNames(mcpInventorySource(t, mcpInventoryRead(t, root))), matrix
			}, func(actual, expected map[string]string) error {
				return mcpCensusCompare("canonical", "source against route matrix", "unexpected", actual, expected)
			})
	})
	t.Run("wire-name", func(t *testing.T) {
		runtime := transcriptcapture.RuntimeGrokBuild
		opts := mcpServerOptions{Profile: mcpProfileFull}
		mcpCensusWitnesses(t, "wire", "wire names for grok-build/full/no-values=false",
			"witself_self_show", "witself_self.show", "entirely_unrelated_name",
			func(t *testing.T) (map[string]string, map[string]string) {
				return mcpListedNames(listings(t, runtime)[opts]), mcpWireNames(t, runtime, mcpProfileMembers(matrix, opts))
			},
			func(actual, expected map[string]string) error { return mcpWireCompare(runtime, opts, expected, actual) })
		t.Run("canonical-key", func(t *testing.T) {
			policy, classes := mcpInventoryPolicy(t, root)
			mcpInventoryJoin(t, mcpInventorySource(t, mcpInventoryRead(t, root)), policy, classes)
		})
		t.Run("collision", func(t *testing.T) {
			edited := maps.Clone(matrix)
			key := "witself.fact.propose.from.transcript"
			edited[key] = key
			_, err := mcpWireProjection(runtime, edited)
			mcpCensusRequire(t, "wire alias collision",
				`operation inventory: MCP grok-build wire alias "witself_fact_propose_from_transcript" is shared by "witself.fact.propose.from.transcript" and "witself.fact.propose_from_transcript"`, err)
		})
	})
	t.Run("profile", func(t *testing.T) {
		for _, noValues := range []bool{false, true} {
			mcpProfileWitnesses(t, noValues, listings, matrix)
		}
	})
	t.Run("unclassified", func(t *testing.T) {
		files := mcpInventoryRead(t, root)
		source := mcpInventorySource(t, files)
		policy, classes := mcpInventoryPolicy(t, root)
		mcpInventoryJoin(t, source, policy, classes)
		edited := bytes.Replace(bytes.ReplaceAll(classes, []byte("\r\n"), []byte("\n")), []byte("\n"+mcpSelfKey+"\n"), []byte("\n"), 1)
		_, err := operationinventory.Join(operationinventory.MCP, source.Operations, policy, mcpClassesPath, edited)
		var failure *operationinventory.Error
		want := fmt.Sprintf("operation inventory: unclassified MCP %q at %s", mcpSelfKey,
			mcpSelfRegistration(t, files))
		if !errors.As(err, &failure) || failure.Kind != "unclassified" || failure.Error() != want {
			t.Fatalf("MCP classification assertion: got %v, want unclassified error %q", err, want)
		}
	})
}

func mcpSelfRegistration(t *testing.T, files map[string][]byte) string {
	t.Helper()
	path := "cmd/witself/mcp.go"
	at := bytes.Index(files[path], []byte("Name:        selfTool,"))
	if at < 0 {
		t.Fatal("self tool registration cite unavailable")
	}
	return fmt.Sprintf("%s:%d", path, 1+bytes.Count(files[path][:at], []byte("\n")))
}

func mcpInventoryRead(t *testing.T, root string) map[string][]byte {
	t.Helper()
	files, err := operationinventory.ReadMCPSources(root)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func mcpInventorySource(t *testing.T, files map[string][]byte) operationinventory.MCPRegistrations {
	t.Helper()
	source, err := operationinventory.DiscoverMCP(files)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func mcpInventoryPolicy(t *testing.T, root string) (operationinventory.Policy, []byte) {
	t.Helper()
	policy, err := operationinventory.ReadPolicy(root)
	if err != nil {
		t.Fatal(err)
	}
	classes, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(mcpClassesPath)))
	if err != nil {
		t.Fatal(err)
	}
	return policy, classes
}

func mcpInventoryJoin(t *testing.T, source operationinventory.MCPRegistrations, policy operationinventory.Policy, classes []byte) {
	t.Helper()
	joined, err := operationinventory.Join(operationinventory.MCP, source.Operations, policy, mcpClassesPath, classes)
	if err != nil {
		t.Fatal(err)
	}
	groups := strings.Split("\n"+strings.ReplaceAll(string(classes), "\r\n", "\n"), "\n[")
	for _, entry := range joined {
		group := entry.Clause.Family
		if entry.OwnerQuestion != "" {
			group = "owner-question " + entry.OwnerQuestion
		} else if !slices.Contains(policy.Clauses, entry.Clause) {
			t.Errorf("MCP %q bound to unknown clause %q", entry.Key, entry.Clause.Family)
		}
		if !slices.ContainsFunc(groups, func(section string) bool {
			body, match := strings.CutPrefix(section, group+"]\n")
			return match && slices.Contains(strings.Fields(body), entry.Key)
		}) {
			t.Errorf("MCP %q was assigned to a different group than %q", entry.Key, group)
		}
	}
	if problems := mcpBindingProblems(joined, mcpAssignmentBindings(classes, policy.Clauses)); len(problems) != 0 {
		t.Fatalf("MCP assignment binding: %s", strings.Join(problems, "\n"))
	}
}

type mcpAssignmentBinding struct {
	clause   operationinventory.Clause
	question string
}

func mcpAssignmentBindings(classes []byte, clauses []operationinventory.Clause) map[string]mcpAssignmentBinding {
	families := make(map[string]operationinventory.Clause)
	for _, clause := range clauses {
		families[clause.Family] = clause
	}
	want := make(map[string]mcpAssignmentBinding)
	var group mcpAssignmentBinding
	for row := range strings.Lines(string(classes)) {
		row = strings.TrimSpace(row)
		switch {
		case row == "", strings.HasPrefix(row, "#"):
			continue
		case strings.HasPrefix(row, "["):
			name := strings.TrimSuffix(row[1:], "]")
			if question, ok := strings.CutPrefix(name, "owner-question "); ok {
				group = mcpAssignmentBinding{question: question}
			} else {
				group = mcpAssignmentBinding{clause: families[name]}
			}
		default:
			key, _, _ := strings.Cut(row, "\t")
			want[key] = group
		}
	}
	return want
}

func mcpBindingProblems(joined []operationinventory.Classification, want map[string]mcpAssignmentBinding) []string {
	seen := make(map[string]bool)
	var problems []string
	for _, got := range joined {
		if seen[got.Key] {
			problems = append(problems, fmt.Sprintf("repeated MCP result key %q", got.Key))
		}
		seen[got.Key] = true
		expected, ok := want[got.Key]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("foreign MCP result key %q", got.Key))
		case got.Clause != expected.clause || got.OwnerQuestion != expected.question:
			problems = append(problems, fmt.Sprintf("MCP binding for %q: got %+v and %q, want %+v and %q",
				got.Key, got.Clause, got.OwnerQuestion, expected.clause, expected.question))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if !seen[key] {
			problems = append(problems, fmt.Sprintf("missing MCP result key %q", key))
		}
	}
	return problems
}

func TestStandaloneMCPBindingWitnesses(t *testing.T) {
	t.Run("first-group", func(t *testing.T) {
		root, err := routeinventory.RepoRoot()
		if err != nil {
			t.Fatal(err)
		}
		source := mcpInventorySource(t, mcpInventoryRead(t, root))
		policy, classes := mcpInventoryPolicy(t, root)
		const heading = "[Local status]\n"
		before, rest, hasHeading := strings.Cut(strings.ReplaceAll(string(classes), "\r\n", "\n"), "\n"+heading)
		status, after, hasNext := strings.Cut(rest, "\n[")
		if !hasHeading || !hasNext {
			t.Fatal("MCP first-group fixture needs Local status between two sections")
		}
		first := heading + status + "\n" + before + "\n[" + after
		t.Run("lf", func(t *testing.T) {
			mcpInventoryJoin(t, source, policy, []byte(first))
		})
		t.Run("crlf", func(t *testing.T) {
			mcpInventoryJoin(t, source, policy, []byte(strings.ReplaceAll(first, "\n", "\r\n")))
		})
		t.Run("wrong-group", func(t *testing.T) {
			wrong := "[Local example]\n" + strings.TrimPrefix(first, heading)
			joined, err := operationinventory.Join(operationinventory.MCP, source.Operations, policy, mcpClassesPath, []byte(wrong))
			var refusal *operationinventory.Error
			want := fmt.Sprintf("operation inventory: unknown standalone clause %q in %s\ngroup at %s:1",
				"Local example", mcpClassesPath, mcpClassesPath)
			if !errors.As(err, &refusal) || refusal.Kind != "unknown clause" || refusal.Error() != want || len(joined) != 0 {
				t.Fatalf("MCP first-group refusal: got %v and %d bindings, want %q and no bindings", err, len(joined), want)
			}
		})
	})

	const status, history, review = "witself.example.status", "witself.example.history", "witself.example.review"
	foreign := operationinventory.Classification{Operation: operationinventory.Operation{Key: "witself.example.foreign"}}
	classes := []byte("# owner-question U01 — Review scope\r\n\r\n[Status]\r\n" + status + "\t2\r\n" +
		"[History [retained]]\r\n" + history + "\r\n# Open decision\r\n[owner-question U01]\r\n" + review + "\r\n")
	clauses := []operationinventory.Clause{
		{Family: "Status", Disposition: "Local", Line: 12},
		{Family: "History [retained]", Disposition: "Hosted", Line: 13},
	}
	exact := []operationinventory.Classification{
		{Operation: operationinventory.Operation{Key: status}, Clause: clauses[0]},
		{Operation: operationinventory.Operation{Key: history}, Clause: clauses[1]},
		{Operation: operationinventory.Operation{Key: review}, OwnerQuestion: "U01"},
	}
	for _, tc := range []struct {
		name string
		edit func([]operationinventory.Classification) []operationinventory.Classification
		want []string
	}{
		{name: "exact", edit: func(rows []operationinventory.Classification) []operationinventory.Classification { return rows }},
		{"family", func(rows []operationinventory.Classification) []operationinventory.Classification {
			rows[0].Clause.Family = "History [retained]"
			return rows
		}, []string{`MCP binding for "witself.example.status": got {Family:History [retained] Disposition:Local Line:12} and "", want {Family:Status Disposition:Local Line:12} and ""`}},
		{"line", func(rows []operationinventory.Classification) []operationinventory.Classification {
			rows[0].Clause.Line++
			return rows
		}, []string{`MCP binding for "witself.example.status": got {Family:Status Disposition:Local Line:13} and "", want {Family:Status Disposition:Local Line:12} and ""`}},
		{"disposition", func(rows []operationinventory.Classification) []operationinventory.Classification {
			rows[0].Clause.Disposition = "Hosted"
			return rows
		}, []string{`MCP binding for "witself.example.status": got {Family:Status Disposition:Hosted Line:12} and "", want {Family:Status Disposition:Local Line:12} and ""`}},
		{"question", func(rows []operationinventory.Classification) []operationinventory.Classification {
			rows[2].OwnerQuestion = "U02"
			return rows
		}, []string{`MCP binding for "witself.example.review": got {Family: Disposition: Line:0} and "U02", want {Family: Disposition: Line:0} and "U01"`}},
		{"missing", func(rows []operationinventory.Classification) []operationinventory.Classification {
			return rows[1:]
		}, []string{`missing MCP result key "witself.example.status"`}},
		{"empty", func([]operationinventory.Classification) []operationinventory.Classification { return nil }, []string{`missing MCP result key "witself.example.history"`, `missing MCP result key "witself.example.review"`, `missing MCP result key "witself.example.status"`}},
		{"repeated", func(rows []operationinventory.Classification) []operationinventory.Classification {
			return append(rows, rows[0])
		}, []string{`repeated MCP result key "witself.example.status"`}},
		{"foreign", func(rows []operationinventory.Classification) []operationinventory.Classification {
			return append(rows, foreign)
		}, []string{`foreign MCP result key "witself.example.foreign"`}},
		{"wrong-count-repeated", func(rows []operationinventory.Classification) []operationinventory.Classification {
			return append(rows, rows[0], rows[1])
		}, []string{`repeated MCP result key "witself.example.status"`, `repeated MCP result key "witself.example.history"`}},
		{"wrong-count-foreign", func(rows []operationinventory.Classification) []operationinventory.Classification {
			return append(rows, rows[0], foreign)
		}, []string{`repeated MCP result key "witself.example.status"`, `foreign MCP result key "witself.example.foreign"`}},
		{"wrong-count-missing", func(rows []operationinventory.Classification) []operationinventory.Classification {
			return append(rows[1:], rows[1], foreign)
		}, []string{`repeated MCP result key "witself.example.history"`, `foreign MCP result key "witself.example.foreign"`, `missing MCP result key "witself.example.status"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mcpBindingProblems(tc.edit(slices.Clone(exact)), mcpAssignmentBindings(classes, clauses))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("MCP binding witness: got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStandaloneMCPDiscovery(t *testing.T) {
	const lifecycle = `package main
func register() {
	registerMemoryLifecycleMCPTool(server, runtimeName, backend, "forget", handler)
	registerMemoryLifecycleMCPTool(server, runtimeName, backend, "restore", handler)
	registerMemoryLifecycleMCPTool(server, runtimeName, backend, "reactivate", handler)
}
func registerMemoryLifecycleMCPTool() {
	mcp.AddTool(server, &mcp.Tool{Name: mcpToolName(runtimeName, "witself.memory."+action)}, handler)
}
`
	const added = `package main
//line virtual.go:90
func registerExample() {
	mcp.AddTool(server, &mcp.Tool{Name: mcpToolName(runtimeName, "witself.example.show")}, handler)
}
`
	expected := map[string]string{
		"witself.memory.forget": "witself.memory.forget", "witself.memory.restore": "witself.memory.restore",
		"witself.memory.reactivate": "witself.memory.reactivate",
	}
	for _, tc := range []struct{ name, first, second, want string }{
		{"ordinary", "added.go", "", `["witself.example.show at cmd/witself/added.go:4"]`},
		{"test-only", "", "added_test.go", ""},
		{"multiple-sites", "added.go", "second.go", `["witself.example.show at cmd/witself/added.go:4, cmd/witself/second.go:4"]`},
		{"unreadable", "", "", ""},
		{"malformed", "", "", ""},
		{"bare-selector", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "cmd", "witself")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			lifecycleSource := lifecycle
			if tc.name == "bare-selector" {
				lifecycleSource = strings.Replace(lifecycle, "\n", "\nvar example = mcp.AddTool\n", 1)
			}
			for name, data := range map[string]string{"lifecycle.go": lifecycleSource, tc.first: added, tc.second: added} {
				if name != "" {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.name == "unreadable" {
				if err := os.Mkdir(filepath.Join(dir, "unreadable.go"), 0o700); err != nil {
					t.Fatal(err)
				}
				files, err := operationinventory.ReadMCPSources(root)
				var pathErr *fs.PathError
				if !errors.As(err, &pathErr) || filepath.Base(pathErr.Path) != "unreadable.go" || files != nil {
					t.Fatal("MCP source read assertion: expected a directory read error for unreadable.go and no sources")
				}
				return
			}
			files := mcpInventoryRead(t, root)
			if tc.name == "malformed" {
				path := "cmd/witself/malformed.go"
				files[path] = []byte("package main\nvar =\n")
				got, err := operationinventory.DiscoverMCP(files)
				var parse scanner.ErrorList
				if !errors.As(err, &parse) || parse[0].Error() != path+":2:5: expected 'IDENT', found '='" || len(got.Operations) != 0 {
					t.Fatalf("MCP source parse assertion: got %v, want malformed.go:2:5 and no registrations", err)
				}
				return
			}
			source, err := operationinventory.DiscoverMCP(files)
			if tc.name == "bare-selector" {
				mcpRegistrationValueRefused(t, source, err, "cmd/witself/lifecycle.go:2")
				return
			}
			if err != nil {
				t.Fatalf("MCP registration discovery assertion: %v", err)
			}
			err = mcpCensusCompare("canonical", "source against route matrix", "unexpected", mcpSourceNames(source), expected)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("MCP test-only source assertion: %v", err)
				}
				return
			}
			mcpCensusRequire(t, "canonical", "operation inventory: MCP source against route matrix: missing []; unexpected "+tc.want, err)
		})
	}
	t.Run("function-value", func(t *testing.T) {
		const call = `(server, &mcp.Tool{Name: mcpToolName(runtimeName, "witself.example.show")}, handler)`
		for _, tc := range []struct{ name, use string }{
			{"take", `_ = (mcp.AddTool[Input, Output])`},
			{"local-duplicate", "again := mcp.AddTool[Input, Output]\nagain" + call},
			{"pass", `accept(mcp.AddTool[Input, Output])`},
			{"return", `return mcp.AddTool[Input, Output]`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				const path = "cmd/witself/example.go"
				program := "package main\nfunc register() {\nmcp.AddTool" + call + "\n//line virtual.go:90\n" + tc.use + "\n}\n"
				result, err := operationinventory.DiscoverMCP(map[string][]byte{
					path: []byte(program), "cmd/witself/lifecycle.go": []byte(lifecycle),
				})
				mcpRegistrationValueRefused(t, result, err, path+":5")
			})
		}
	})
}

func mcpRegistrationValueRefused(t *testing.T, result operationinventory.MCPRegistrations, err error, site string) {
	t.Helper()
	var refusal *operationinventory.Error
	want := "operation inventory: unsupported MCP registration value use at " + site
	if !errors.As(err, &refusal) || refusal.Kind != "MCP source shape" || refusal.Error() != want ||
		len(result.Operations) != 0 || len(result.NameSources) != 0 {
		t.Fatalf("MCP registration value assertion: got %v and %d registrations, want %q and no sites", err, len(result.Operations), want)
	}
}

type mcpRuntimeListings map[string]map[mcpServerOptions]map[string]bool

type mcpEnumerationVisit struct {
	runtime string
	opts    mcpServerOptions
}

func mcpRequireEnumerationVisits(t *testing.T, visits map[mcpEnumerationVisit]int, runtimes ...string) {
	t.Helper()
	expected := make(map[mcpEnumerationVisit]bool)
	for _, runtime := range runtimes {
		for _, profile := range []string{"full", "read-only", "curator-preview", "curator-apply"} {
			for _, noValues := range []bool{false, true} {
				visit := mcpEnumerationVisit{runtime, mcpServerOptions{Profile: profile, NoValueTools: noValues}}
				expected[visit] = true
				if visits[visit] != 1 {
					t.Errorf("MCP enumeration visits for %q/%s/no-values=%t: got %d, want 1", runtime, profile, noValues, visits[visit])
				}
			}
		}
	}
	for visit, count := range visits {
		if !expected[visit] {
			t.Errorf("MCP enumeration visits for %q/%s/no-values=%t: got %d, want 0", visit.runtime, visit.opts.Profile, visit.opts.NoValueTools, count)
		}
	}
}

func mcpEnumerateRuntimes(t *testing.T, list func(*testing.T, string) map[mcpServerOptions]map[string]bool) mcpRuntimeListings {
	t.Helper()
	got := make(mcpRuntimeListings)
	for _, runtime := range []string{"", transcriptcapture.RuntimeGrokBuild, transcriptcapture.RuntimeAntigravity} {
		got[runtime] = list(t, runtime)
	}
	return got
}

func mcpEnumerationCompare(listings mcpRuntimeListings) error {
	want := make(map[string]string)
	got := make(map[string]string)
	for _, runtime := range []string{"", "antigravity", "grok-build"} {
		for _, opts := range mcpExpectedOptions() {
			key := fmt.Sprintf("%s/%s/no-values=%t", runtime, opts.Profile, opts.NoValueTools)
			want[key] = key
		}
	}
	for runtime, profiles := range listings {
		for opts := range profiles {
			key := fmt.Sprintf("%s/%s/no-values=%t", runtime, opts.Profile, opts.NoValueTools)
			got[key] = key
		}
	}
	return mcpCensusCompare("enumeration", "listed runtime/profile grid", "unexpected", got, want)
}

func TestStandaloneMCPEnumeration(t *testing.T) {
	enumerate := func(t *testing.T) mcpRuntimeListings {
		t.Helper()
		return mcpEnumerateRuntimes(t, func(t *testing.T, runtime string) map[mcpServerOptions]map[string]bool {
			profiles, _ := mcpToolMatrixProfiles(t, runtime, nil)
			return profiles
		})
	}
	t.Run("grid", func(t *testing.T) {
		listings := enumerate(t)
		if err := mcpEnumerationCompare(listings); err != nil {
			t.Fatalf("MCP complete grid assertion: %v", err)
		}
		for _, wire := range []struct{ runtime, self, curator string }{
			{"", "witself.self.show", "witself.memory.curation.status"},
			{"grok-build", "witself_self_show", "witself_memory_curation_status"},
			{"antigravity", "witself.self.show", "witself.memory.curation.status"},
		} {
			for _, opts := range mcpExpectedOptions() {
				name := wire.self
				if opts.Profile == mcpProfileCuratorPreview || opts.Profile == mcpProfileCuratorApply {
					name = wire.curator
				}
				if !listings[wire.runtime][opts][name] {
					t.Errorf("MCP wire name assertion for %s/%s/no-values=%t: missing %q", wire.runtime, opts.Profile, opts.NoValueTools, name)
				}
			}
		}
	})
	t.Run("omitted-profile", func(t *testing.T) {
		actual := enumerate(t)
		delete(actual["grok-build"], mcpServerOptions{Profile: "curator-apply", NoValueTools: true})
		mcpCensusRequire(t, "enumeration", `operation inventory: MCP listed runtime/profile grid: missing ["grok-build/curator-apply/no-values=true"]; unexpected []`, mcpEnumerationCompare(actual))
	})
	t.Run("omitted-runtime", func(t *testing.T) {
		actual := enumerate(t)
		delete(actual, "antigravity")
		mcpCensusRequire(t, "enumeration", `operation inventory: MCP listed runtime/profile grid: missing ["antigravity/curator-apply/no-values=false" "antigravity/curator-apply/no-values=true" "antigravity/curator-preview/no-values=false" "antigravity/curator-preview/no-values=true" "antigravity/full/no-values=false" "antigravity/full/no-values=true" "antigravity/read-only/no-values=false" "antigravity/read-only/no-values=true"]; unexpected []`, mcpEnumerationCompare(actual))
	})
	t.Run("foreign-option", func(t *testing.T) {
		actual := enumerate(t)
		actual["antigravity"][mcpServerOptions{Profile: "extra"}] = nil
		mcpCensusRequire(t, "enumeration", `operation inventory: MCP listed runtime/profile grid: missing []; unexpected ["antigravity/extra/no-values=false"]`, mcpEnumerationCompare(actual))
	})
	t.Run("ordinary-cleanup", func(t *testing.T) {
		var session *mcp.ClientSession
		var closed []string
		hooks := mcpToolMatrixHooks{wrapClose: mcpObserveCloses(t, &closed)}
		if !t.Run("session", func(t *testing.T) {
			mcpToolMatrixIsolate(t)
			session = mcpToolMatrixSession(t, configuredMCPBackend{}, "", mcpServerOptions{}, hooks)
			mcpToolMatrixToolNames(t, session)
		}) {
			return
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := session.ListTools(ctx, &mcp.ListToolsParams{})
		if !errors.Is(err, mcp.ErrConnectionClosed) || ctx.Err() != nil {
			t.Errorf("MCP list after cleanup: got %v, want a closed connection with an active context", err)
		}
		if want := []string{"client", "server"}; !slices.Equal(closed, want) {
			t.Errorf("MCP ordinary close calls: got %v, want %v", closed, want)
		}
	})
	for _, tc := range []struct {
		name, wantError string
		closed          []string
		listRequests    int32
	}{
		{"list", "list MCP profile tools", []string{"client", "server"}, 1},
		{"connect", "connect MCP matrix client", []string{"server"}, 0},
		{"server-connect", "connect MCP matrix server", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var callbacks, closed []string
			wrapClose := mcpObserveCloses(t, &closed)
			var sent int32
			var received atomic.Int32
			previousTransport := http.DefaultTransport
			previousHomes := make(map[string]string)
			for _, name := range []string{"HOME", "USERPROFILE", "WITSELF_HOME", "DSH_HOME"} {
				previousHomes[name] = t.TempDir()
				t.Setenv(name, previousHomes[name])
			}
			t.Run("session", func(t *testing.T) {
				mcpToolMatrixIsolate(t)
				homes := make(map[string]string)
				for name := range previousHomes {
					homes[name] = os.Getenv(name)
				}
				server := newWitselfMCPServerForRuntimeOptions(configuredMCPBackend{}, "", mcpServerOptions{})
				clientPipe, serverPipe := mcp.NewInMemoryTransports()
				var clientTransport, serverTransport mcp.Transport = clientPipe, serverPipe
				reject := mcpRejectedConnect(func(ctx context.Context) (mcp.Connection, error) {
					if ctx != t.Context() {
						t.Error("MCP connect context assertion: expected the subtest context")
					}
					return nil, errors.New("injected connect failure")
				})
				switch tc.name {
				case "connect":
					clientTransport = reject
				case "server-connect":
					serverTransport = reject
				}
				server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
					return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
						if method == "tools/list" {
							received.Add(1)
							return nil, errors.New("injected list failure")
						}
						return next(ctx, method, req)
					}
				})
				hooks := mcpToolMatrixHooks{
					wrapClose: wrapClose,
					outgoing: func(next mcp.MethodHandler) mcp.MethodHandler {
						return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
							if method == "tools/list" {
								sent++
								if ctx != t.Context() || ctx.Err() != nil {
									t.Error("MCP list context assertion: expected the active subtest context")
								}
								mcpRequireIsolatedHomes(t, homes, previousHomes)
							}
							return next(ctx, method, req)
						}
					},
				}
				session, err := mcpToolMatrixConnect(t, server, clientTransport, serverTransport, hooks, func(side string, closeSession func() error) {
					if !errors.Is(t.Context().Err(), context.Canceled) {
						t.Error("MCP cleanup context assertion: subtest context was still active")
					}
					if _, denied := http.DefaultTransport.(mcpToolMatrixRoundTripFunc); !denied {
						t.Error("MCP cleanup ordering assertion: transport isolation ended before session close")
					}
					for name, home := range homes {
						if os.Getenv(name) != home {
							t.Errorf("MCP cleanup ordering assertion: %s was restored before session close", name)
						}
					}
					_ = closeSession()
					callbacks = append(callbacks, side)
				})
				if err == nil {
					_, err = mcpToolMatrixList(t, session)
				}
				if err == nil || err.Error() != tc.wantError {
					t.Fatalf("MCP failure assertion: got %v, want %q", err, tc.wantError)
				}
			})
			if !slices.Equal(callbacks, tc.closed) {
				t.Errorf("MCP session cleanup callbacks: got %v, want %v", callbacks, tc.closed)
			}
			if !slices.Equal(closed, tc.closed) {
				t.Errorf("MCP injected close calls: got %v, want %v", closed, tc.closed)
			}
			if got := received.Load(); sent != tc.listRequests || got != tc.listRequests {
				t.Errorf("MCP injected list requests: sent %d and received %d, want %d each", sent, got, tc.listRequests)
			}
			if http.DefaultTransport != previousTransport {
				t.Error("MCP isolation restoration assertion: transport was not restored")
			}
			for name, home := range previousHomes {
				if os.Getenv(name) != home {
					t.Errorf("MCP isolation restoration assertion: %s was not restored", name)
				}
			}
		})
	}
}

func mcpObserveCloses(t *testing.T, closed *[]string) func(string, func() error) func() error {
	return func(side string, closeSession func() error) func() error {
		var called bool
		t.Cleanup(func() {
			if !called {
				// Release the in-memory sessions even when the close assertion fails.
				_ = closeSession()
			}
		})
		return func() error {
			called = true
			err := closeSession()
			if err == nil {
				*closed = append(*closed, side)
			}
			return err
		}
	}
}

func mcpRequireIsolatedHomes(t *testing.T, homes, previous map[string]string) {
	t.Helper()
	seen := make(map[string]bool)
	for name, home := range homes {
		if home == "" || home == previous[name] || home != os.Getenv(name) || seen[home] {
			t.Errorf("MCP list home isolation assertion: %s did not use a distinct temporary home", name)
		}
		if info, err := os.Stat(home); err != nil || !info.IsDir() {
			t.Errorf("MCP list home isolation assertion: %s was not a directory", name)
		}
		seen[home] = true
	}
}

type mcpRejectedConnect func(context.Context) (mcp.Connection, error)

func (reject mcpRejectedConnect) Connect(ctx context.Context) (mcp.Connection, error) {
	return reject(ctx)
}

func mcpSourceNames(source operationinventory.MCPRegistrations) map[string]string {
	names := make(map[string]string)
	for _, op := range source.Operations {
		var sites []string
		for _, site := range op.Sites {
			sites = append(sites, fmt.Sprintf("%s:%d", site.File, site.Line))
		}
		names[op.Key] = op.Key + " at " + strings.Join(sites, ", ")
	}
	return names
}

func mcpProfileMembers(matrix map[string]string, opts mcpServerOptions) map[string]string {
	members := make(map[string]string)
	if opts.Profile == mcpProfileCuratorPreview || opts.Profile == mcpProfileCuratorApply {
		for name := range matrix {
			if strings.HasPrefix(name, "witself.memory.curation.") {
				members[name] = name
			}
		}
		for _, action := range []string{"request", "cancel", "rollback"} {
			delete(members, "witself.memory.curation."+action)
		}
		if opts.Profile == mcpProfileCuratorPreview {
			delete(members, mcpApplyKey)
		}
	} else {
		members = maps.Clone(matrix)
		if opts.Profile == mcpProfileReadOnly {
			for _, name := range mcpMutatingToolNames("") {
				delete(members, name)
			}
		}
	}
	if opts.NoValueTools {
		for _, name := range mcpValueReturningSecretToolNames("") {
			delete(members, name)
		}
	}
	return members
}

func mcpExpectedOptions() []mcpServerOptions {
	return []mcpServerOptions{
		{Profile: mcpProfileFull}, {Profile: mcpProfileFull, NoValueTools: true},
		{Profile: mcpProfileReadOnly}, {Profile: mcpProfileReadOnly, NoValueTools: true},
		{Profile: mcpProfileCuratorPreview}, {Profile: mcpProfileCuratorPreview, NoValueTools: true},
		{Profile: mcpProfileCuratorApply}, {Profile: mcpProfileCuratorApply, NoValueTools: true},
	}
}

func mcpWireNames(t *testing.T, runtime string, members map[string]string) map[string]string {
	t.Helper()
	names, err := mcpWireProjection(runtime, members)
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func mcpWireProjection(runtime string, members map[string]string) (map[string]string, error) {
	names := make(map[string]string)
	for _, key := range slices.Sorted(maps.Keys(members)) {
		name := mcpToolName(runtime, key)
		if first, ok := names[name]; ok {
			return nil, &mcpCensusError{kind: "wire alias collision",
				message: fmt.Sprintf("operation inventory: MCP %s wire alias %q is shared by %q and %q", runtime, name, first, key)}
		}
		names[name] = key
	}
	return names, nil
}

func mcpListedNames(members map[string]bool) map[string]string {
	names := make(map[string]string)
	for name := range members {
		names[name] = name
	}
	return names
}

func mcpProfileCompare(opts mcpServerOptions, expected, actual map[string]string) error {
	return mcpCensusCompare("profile", fmt.Sprintf("profile %s/no-values=%t", opts.Profile, opts.NoValueTools), "forbidden", actual, expected)
}

func mcpWireCompare(runtime string, opts mcpServerOptions, expected, actual map[string]string) error {
	return mcpCensusCompare("wire", fmt.Sprintf("wire names for %s/%s/no-values=%t", runtime, opts.Profile, opts.NoValueTools), "unexpected", actual, expected)
}

type mcpCensusError struct{ kind, message string }

func (e *mcpCensusError) Error() string { return e.message }

func mcpCensusCompare(kind, scope, extraLabel string, actual, expected map[string]string) error {
	var missing, extra []string
	for _, key := range slices.Sorted(maps.Keys(expected)) {
		if _, ok := actual[key]; !ok {
			missing = append(missing, key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(actual)) {
		if _, ok := expected[key]; !ok {
			extra = append(extra, actual[key])
		}
	}
	if len(missing)+len(extra) == 0 {
		return nil
	}
	return &mcpCensusError{kind: kind,
		message: fmt.Sprintf("operation inventory: MCP %s: missing %q; %s %q", scope, missing, extraLabel, extra)}
}

type mcpCensusReporter interface {
	Helper()
	Fatalf(string, ...any)
}

func mcpCensusRequire(t mcpCensusReporter, kind, want string, err error) {
	t.Helper()
	var failure *mcpCensusError
	if !errors.As(err, &failure) || failure.kind != kind || failure.Error() != want {
		t.Fatalf("MCP %s assertion: got %v, want %q", kind, err, want)
	}
}

type mcpCensusRecordingReporter struct {
	failures []string
}

func (*mcpCensusRecordingReporter) Helper() {}

func (r *mcpCensusRecordingReporter) Fatalf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func TestStandaloneMCPRefusalReporter(t *testing.T) {
	for _, tc := range []struct {
		name, kind, message string
		want                []string
	}{
		{"wrong-kind", "wire", "expected", []string{`MCP canonical assertion: got expected, want "expected"`}},
		{"wrong-text", "canonical", "different", []string{`MCP canonical assertion: got different, want "expected"`}},
		{"match", "canonical", "expected", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reporter mcpCensusRecordingReporter
			mcpCensusRequire(&reporter, "canonical", "expected", &mcpCensusError{kind: tc.kind, message: tc.message})
			if !slices.Equal(reporter.failures, tc.want) {
				t.Fatalf("MCP refusal reporter assertion: got %q, want %q", reporter.failures, tc.want)
			}
		})
	}
}

func mcpCensusWitnesses(t *testing.T, kind, scope, key, near, far string,
	load func(*testing.T) (actual, expected map[string]string), compare func(actual, expected map[string]string) error) {
	t.Helper()
	for _, tc := range []struct {
		name, remove, add string
	}{
		{"replacement", key, near}, {"missing", "", near}, {"extra", key, ""}, {"far", key, far},
	} {
		t.Run(tc.name, func(t *testing.T) {
			actual, expected := load(t)
			if err := compare(actual, expected); err != nil {
				t.Fatal(err)
			}
			edited := maps.Clone(expected)
			var missing, extra []string
			delete(edited, tc.remove)
			if tc.add != "" {
				edited[tc.add] = tc.add
				missing = []string{tc.add}
			}
			if tc.remove != "" {
				extra = []string{actual[tc.remove]}
			}
			want := fmt.Sprintf("operation inventory: MCP %s: missing %q; unexpected %q", scope, missing, extra)
			mcpCensusRequire(t, kind, want, compare(actual, edited))
		})
	}
}

func mcpProfileWitnesses(t *testing.T, noValues bool, listings func(*testing.T, string) map[mcpServerOptions]map[string]bool, matrix map[string]string) {
	t.Helper()
	for _, tc := range []struct {
		profile, name, edit string
		missing, forbidden  []string
	}{
		{mcpProfileCuratorPreview, "forbidden", mcpApplyKey, nil, []string{mcpApplyKey}},
		{mcpProfileCuratorApply, "missing", mcpApplyKey, []string{mcpApplyKey}, nil},
		{mcpProfileCuratorPreview, "far", "witself.unrelated.tool", nil, []string{"witself.unrelated.tool"}},
	} {
		t.Run(fmt.Sprintf("%s-values-%t", tc.name, noValues), func(t *testing.T) {
			opts := mcpServerOptions{Profile: tc.profile, NoValueTools: noValues}
			profiles := listings(t, "")
			actual := mcpListedNames(profiles[opts])
			expected := mcpProfileMembers(matrix, opts)
			if err := mcpProfileCompare(opts, expected, actual); err != nil {
				t.Fatal(err)
			}
			if tc.missing != nil {
				delete(actual, tc.edit)
			} else {
				apply := mcpServerOptions{Profile: mcpProfileCuratorApply, NoValueTools: noValues}
				if tc.edit == mcpApplyKey && !profiles[apply][mcpApplyKey] {
					t.Fatal("curator-apply listing lacks apply")
				}
				actual[tc.edit] = tc.edit
			}
			want := fmt.Sprintf("operation inventory: MCP profile %s/no-values=%t: missing %q; forbidden %q", tc.profile, noValues, tc.missing, tc.forbidden)
			mcpCensusRequire(t, "profile", want, mcpProfileCompare(opts, expected, actual))
		})
	}
}
