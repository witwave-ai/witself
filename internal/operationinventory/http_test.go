package operationinventory

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/witwave-ai/witself/internal/routeinventory"
)

const (
	httpClasses      = "http.classes"
	transcriptDetail = "GET /v1/transcripts/{transcript}"
	healthKey        = "ANY /healthz"
)

type httpInput struct {
	root              string
	document, classes []byte
	operations        []Operation
}

var readHTTPInput = sync.OnceValues(func() (httpInput, error) {
	repoRoot, err := routeinventory.RepoRoot()
	if err != nil {
		return httpInput{}, err
	}
	routes, err := routeinventory.ServerRoutes(repoRoot)
	if err != nil {
		return httpInput{}, err
	}
	document, err := readPolicy(repoRoot)
	if err != nil {
		return httpInput{}, err
	}
	classes, err := os.ReadFile(filepath.Join(repoRoot, "internal", "operationinventory", "testdata", httpClasses))
	if err != nil {
		return httpInput{}, err
	}
	input := httpInput{root: repoRoot, document: document, classes: classes}
	for _, route := range routes {
		method := route.Method
		if method == "" {
			method = "ANY"
		}
		op := Operation{Key: method + " " + route.Path}
		for _, site := range route.Sites {
			file, err := filepath.Rel(repoRoot, site.File)
			if err != nil {
				return httpInput{}, err
			}
			op.Sites = append(op.Sites, Site{File: filepath.ToSlash(file), Line: site.Line})
		}
		input.operations = append(input.operations, op)
	}
	return input, nil
})

func census(t *testing.T) (httpInput, Policy) {
	t.Helper()
	input, err := readHTTPInput()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := parsePolicy(input.document)
	if err != nil {
		t.Fatal(err)
	}
	return input, policy
}

func TestStandaloneHTTPOperations(t *testing.T) {
	input, policy := census(t)
	t.Run("healthy", func(t *testing.T) {
		result, err := Join(HTTP, input.operations, policy, httpClasses, input.classes)
		if err != nil {
			t.Fatal(err)
		}
		if len(result) == 0 || len(result) != len(input.operations) {
			t.Fatalf("HTTP census joined %d of %d discovered operations", len(result), len(input.operations))
		}
	})
	t.Run("unclassified", func(t *testing.T) {
		ops, i := copyOperation(t, input, healthKey)
		site := ops[i].Sites[0]
		ops = append(ops, Operation{Key: "ANY /census-example", Sites: []Site{site}})
		_, err := Join(HTTP, ops, policy, httpClasses, input.classes)
		expectFailure(t, "unclassified registration", fmt.Sprintf("operation inventory: unclassified HTTP \"ANY /census-example\" at %s:%d", site.File, site.Line), err)

		ops, i = copyOperation(t, input, healthKey)
		ops[i].Key = "ANY /healthx"
		_, err = Join(HTTP, ops, policy, httpClasses, input.classes)
		expectFailure(t, "one-byte neighbour", fmt.Sprintf("operation inventory: unclassified HTTP %q at %s:%d", ops[i].Key, site.File, site.Line), err)

		ops, i = copyOperation(t, input, transcriptDetail)
		if len(ops[i].Sites) != 2 {
			t.Fatalf("fixture needs two transcript detail sites, has %d", len(ops[i].Sites))
		}
		first, second := ops[i].Sites[0], ops[i].Sites[1]
		_, err = Join(HTTP, ops, policy, httpClasses, editLine(t, input.classes, transcriptDetail+"\t2", ""))
		expectFailure(t, "unclassified registration with two sites", fmt.Sprintf("operation inventory: unclassified HTTP %q at %s:%d\nalso registered at %s:%d", transcriptDetail, first.File, first.Line, second.File, second.Line), err)
	})
	t.Run("stale", func(t *testing.T) {
		for _, leaf := range []struct{ name, key string }{{"first", healthKey}, {"last", "GET /v1/self"}} {
			t.Run(leaf.name, func(t *testing.T) {
				ops, i := copyOperation(t, input, leaf.key)
				line := lineOf(t, input.classes, leaf.key)
				_, err := Join(HTTP, slices.Delete(ops, i, i+1), policy, httpClasses, input.classes)
				expectFailure(t, "stale assignment", fmt.Sprintf("operation inventory: stale HTTP assignment %q in http.classes\nassignment at http.classes:%d", leaf.key, line), err)
			})
		}
		ops, i := copyOperation(t, input, healthKey)
		ops[i].Sites[0].Line++
		result, err := Join(HTTP, ops, policy, httpClasses, input.classes)
		if err != nil || !slices.Equal(result[i].Sites, ops[i].Sites) {
			t.Fatalf("moved registration provenance: result %v, error %v", err == nil, err)
		}
		classes := editLine(t, input.classes, healthKey, "")
		site := ops[i].Sites[0]
		_, err = Join(HTTP, ops, policy, httpClasses, classes)
		expectFailure(t, "moved registration diagnostic", fmt.Sprintf("operation inventory: unclassified HTTP %q at %s:%d", healthKey, site.File, site.Line), err)
	})
	t.Run("ambiguous", func(t *testing.T) {
		const key = "GET /v1/transcripts"
		for _, leaf := range []struct{ name, other string }{{"within", "POST /v1/transcripts"}, {"across", "GET /v1/fact-candidates"}} {
			t.Run(leaf.name, func(t *testing.T) {
				line := lineOf(t, input.classes, leaf.other)
				first := lineOf(t, input.classes, key)
				_, err := Join(HTTP, input.operations, policy, httpClasses, editLine(t, input.classes, leaf.other, key))
				expectFailure(t, "duplicate assignment declarations", fmt.Sprintf("operation inventory: ambiguous HTTP %q at http.classes:%d\nfirst declared at http.classes:%d", key, line, first), err)
			})
		}
	})
	t.Run("conditional-sites", func(t *testing.T) {
		siteCount := func(assertion, key string, sites []Site, declared int) {
			t.Helper()
			ops, i := copyOperation(t, input, key)
			ops[i].Sites = sites
			cites := make([]string, len(sites))
			for j, site := range sites {
				cites[j] = fmt.Sprintf("%s:%d", site.File, site.Line)
			}
			_, err := Join(HTTP, ops, policy, httpClasses, input.classes)
			expectFailure(t, assertion, fmt.Sprintf("operation inventory: HTTP %q has %d registration sites, http.classes says %d: %s", key, len(sites), declared, strings.Join(cites, ", ")), err)
		}
		ops, i := copyOperation(t, input, transcriptDetail)
		declared := ops[i].Sites
		if len(declared) != 2 {
			t.Fatalf("fixture needs two transcript detail sites, has %d", len(declared))
		}
		extra := Site{File: declared[1].File, Line: declared[1].Line + 1}
		siteCount("one site fewer than declared", transcriptDetail, declared[:1], 2)
		siteCount("one site more than declared", transcriptDetail, append(slices.Clone(declared), extra), 2)
		siteCount("far from the declared count", transcriptDetail, append(slices.Clone(declared), extra, extra, extra, extra, extra, extra, extra), 2)
		ops, i = copyOperation(t, input, healthKey)
		siteCount("second site on a key without a count", healthKey, append(ops[i].Sites, extra), 1)
		checkConflictingListeners(t)
	})
}

func copyOperation(t *testing.T, input httpInput, key string) ([]Operation, int) {
	t.Helper()
	ops := slices.Clone(input.operations)
	i := slices.IndexFunc(ops, func(op Operation) bool { return op.Key == key })
	if i == -1 {
		t.Fatalf("fixture registration missing for %q", key)
	}
	ops[i].Sites = slices.Clone(ops[i].Sites)
	return ops, i
}

func checkConflictingListeners(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	source := `package sample
func first() { mux.HandleFunc("GET /example", handler) }
func second() { mux.HandleFunc("GET /example", handler) }
`
	if err := os.WriteFile(filepath.Join(dir, "registrations.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := routeinventory.ParseDir(dir, map[string]routeinventory.Listener{"first": routeinventory.ListenerAPI, "second": routeinventory.ListenerHealth})
	if err == nil || !strings.Contains(err.Error(), `conflicting listeners "api" and "health"`) {
		t.Fatalf("listener conflict: %v", err)
	}
}

func expectFailure(t *testing.T, assertion, want string, err error) {
	t.Helper()
	if _, typed := err.(*Error); !typed || err.Error() != want {
		t.Fatalf("%s: got %v, want %q", assertion, err, want)
	}
}

func lineOf(t *testing.T, data []byte, line string) int {
	t.Helper()
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	i := slices.Index(lines, line)
	if i == -1 || slices.Contains(lines[i+1:], line) {
		t.Fatalf("fixture needs exactly one line %q", line)
	}
	return i + 1
}

func editLine(t *testing.T, data []byte, old, replacement string) []byte {
	t.Helper()
	line := lineOf(t, data, old)
	lines := bytes.Split(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), []byte("\n"))
	lines[line-1] = []byte(replacement)
	return bytes.Join(lines, []byte("\n"))
}
