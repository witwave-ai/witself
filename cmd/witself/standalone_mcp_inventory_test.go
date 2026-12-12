package main

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	listings := func(t *testing.T, runtime string) map[mcpServerOptions]map[string]bool {
		t.Helper()
		if live[runtime] == nil {
			live[runtime], _ = mcpToolMatrixProfiles(t, runtime)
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
			for _, opts := range mcpExpectedOptions() {
				if err := mcpProfileCompare(opts, mcpProfileMembers(matrix, opts), mcpListedNames(actual[opts])); err != nil {
					t.Error(err)
				}
			}
		})
		t.Run("wire", func(t *testing.T) {
			for _, runtime := range []string{"", transcriptcapture.RuntimeGrokBuild, transcriptcapture.RuntimeAntigravity} {
				actual := listings(t, runtime)
				for _, opts := range mcpExpectedOptions() {
					expected := mcpWireNames(t, runtime, mcpProfileMembers(matrix, opts))
					if err := mcpWireCompare(runtime, opts, expected, mcpListedNames(actual[opts])); err != nil {
						t.Error(err)
					}
				}
			}
		})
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
	if len(joined) == 0 {
		t.Fatal("MCP classifications are empty")
	}
	groups := strings.Split(strings.ReplaceAll(string(classes), "\r\n", "\n"), "\n[")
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

func mcpCensusRequire(t *testing.T, kind, want string, err error) {
	t.Helper()
	var failure *mcpCensusError
	if !errors.As(err, &failure) || failure.kind != kind || failure.Error() != want {
		t.Fatalf("MCP %s assertion: got %v, want %q", kind, err, want)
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
