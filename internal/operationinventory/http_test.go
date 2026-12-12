package operationinventory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/witwave-ai/witself/internal/routeinventory"
)

const httpClasses = "http.classes"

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
	input.operations, err = httpOperations(repoRoot, routes)
	return input, err
})

func httpOperations(root string, routes []routeinventory.Route) ([]Operation, error) {
	var operations []Operation
	for _, route := range routes {
		method := route.Method
		if method == "" {
			method = "ANY"
		}
		op := Operation{Key: method + " " + route.Path}
		for _, site := range route.Sites {
			file, err := filepath.Rel(root, site.File)
			if err != nil {
				return nil, err
			}
			op.Sites = append(op.Sites, Site{File: filepath.ToSlash(file), Line: site.Line})
		}
		if route.Method == "ANY" {
			first := op.Sites[0]
			return nil, fatal("reserved method", "HTTP route declares the reserved method %q at %s:%d", route.Method, first.File, first.Line)
		}
		operations = append(operations, op)
	}
	return operations, nil
}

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
		want, _ := readClassRows(input.classes, policy)
		checkBindings(t, len(input.operations), result, want)
	})
	t.Run("reserved_method", func(t *testing.T) {
		root := t.TempDir()
		route := routeinventory.Route{Path: "/example", Sites: []routeinventory.Site{
			{File: filepath.Join(root, "nested", "first.go"), Line: 4},
			{File: filepath.Join(root, "nested", "second.go"), Line: 7},
		}}
		const diagnostic = `operation inventory: HTTP route declares the reserved method "ANY" at nested/first.go:4`
		route.Method = "ANY"
		_, err := httpOperations(root, []routeinventory.Route{route})
		expectKind(t, "reserved method with two sites", "reserved method", diagnostic, err)
		route.Sites = append(route.Sites, routeinventory.Site{File: filepath.Join(root, "last.go"), Line: 9})
		_, err = httpOperations(root, []routeinventory.Route{route})
		expectKind(t, "reserved method with three sites", "reserved method", diagnostic, err)

		for _, spell := range []struct{ method, key string }{{"any", "any /example"}, {"AnY", "AnY /example"}, {"", "ANY /example"}} {
			route.Method = spell.method
			got, err := httpOperations(root, []routeinventory.Route{route})
			want := []Operation{{Key: spell.key, Sites: []Site{{File: "nested/first.go", Line: 4}, {File: "nested/second.go", Line: 7}, {File: "last.go", Line: 9}}}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("method %q adaptation: got %+v, error %v, want %+v", route.Method, got, err, want)
			}
		}
		if _, err := httpOperations("relative", []routeinventory.Route{route}); err == nil {
			t.Fatal("relative root accepted an absolute registration site")
		}
	})
	checkUnclassified := func(t *testing.T, input httpInput, policy Policy) {
		single := exampleKey(t, input, 1)
		if single == "" {
			return
		}
		ops, i := copyOperation(t, input, single)
		site := ops[i].Sites[0]
		missing := "ANY /census-example"
		for slices.ContainsFunc(ops, func(op Operation) bool { return op.Key == missing }) {
			missing += "x"
		}
		ops = append(ops, Operation{Key: missing, Sites: []Site{site}})
		_, err := Join(HTTP, ops, policy, httpClasses, input.classes)
		expectFailure(t, "unclassified registration", fmt.Sprintf("operation inventory: unclassified HTTP %q at %s:%d", missing, site.File, site.Line), err)

		double := exampleKey(t, input, 2)
		if double == "" {
			return
		}
		ops, i = copyOperation(t, input, double)
		first, second := ops[i].Sites[0], ops[i].Sites[1]
		_, err = Join(HTTP, ops, policy, httpClasses, editLine(t, input.classes, double+"\t2", ""))
		expectFailure(t, "unclassified registration with two sites", fmt.Sprintf("operation inventory: unclassified HTTP %q at %s:%d\nalso registered at %s:%d", double, first.File, first.Line, second.File, second.Line), err)
	}
	t.Run("unclassified", func(t *testing.T) { checkUnclassified(t, input, policy) })
	t.Run("stale", func(t *testing.T) {
		_, rows := readClassRows(input.classes, policy)
		if len(rows) == 0 {
			t.Fatal("fixture lacks assignment rows")
		}
		for _, leaf := range []struct{ name, row string }{{"first", rows[0]}, {"last", rows[len(rows)-1]}} {
			t.Run(leaf.name, func(t *testing.T) {
				key, _, _ := strings.Cut(leaf.row, "\t")
				ops, i := copyOperation(t, input, key)
				line := lineOf(t, input.classes, leaf.row)
				_, err := Join(HTTP, slices.Delete(ops, i, i+1), policy, httpClasses, input.classes)
				expectKind(t, "stale assignment", "stale", fmt.Sprintf("operation inventory: stale HTTP assignment %q in http.classes\nassignment at http.classes:%d", key, line), err)
			})
		}
	})
	checkMovement := func(t *testing.T, input httpInput, policy Policy) {
		single := exampleKey(t, input, 1)
		if single == "" {
			return
		}
		ops, i := copyOperation(t, input, single)
		ops[i].Sites[0].Line++
		result, err := Join(HTTP, ops, policy, httpClasses, input.classes)
		if err != nil || !slices.Equal(result[i].Sites, ops[i].Sites) {
			t.Fatalf("moved registration provenance: result %v, error %v", err == nil, err)
		}
		classes := editLine(t, input.classes, single, "")
		site := ops[i].Sites[0]
		_, err = Join(HTTP, ops, policy, httpClasses, classes)
		expectFailure(t, "moved registration diagnostic", fmt.Sprintf("operation inventory: unclassified HTTP %q at %s:%d", single, site.File, site.Line), err)
	}
	t.Run("movement", func(t *testing.T) { checkMovement(t, input, policy) })
	t.Run("ambiguous", func(t *testing.T) {
		policy := Policy{Clauses: []Clause{{Family: "First"}, {Family: "Second"}}}
		for _, leaf := range []struct{ name, classes string }{
			{"within", "[First]\nGET /example\nGET /other\nGET /example"},
			{"across", "[First]\nGET /example\n[Second]\nGET /example"},
		} {
			t.Run(leaf.name, func(t *testing.T) {
				_, err := Join(HTTP, nil, policy, httpClasses, []byte(leaf.classes))
				expectFailure(t, "duplicate assignment declarations", "operation inventory: ambiguous HTTP \"GET /example\" at http.classes:4\nfirst declared at http.classes:2", err)
			})
		}
	})
	checkConditionalSites := func(t *testing.T, input httpInput, policy Policy) {
		siteCount := func(assertion, key string, sites []Site, declared int) {
			t.Helper()
			ops, i := copyOperation(t, input, key)
			ops[i].Sites = sites
			_, err := Join(HTTP, ops, policy, httpClasses, input.classes)
			expectSiteCount(t, assertion, key, sites, declared, err)
		}
		double := exampleKey(t, input, 2)
		single := exampleKey(t, input, 1)
		if double == "" || single == "" {
			return
		}
		ops, i := copyOperation(t, input, double)
		declared := ops[i].Sites
		extra := Site{File: declared[1].File, Line: declared[1].Line + 1}
		short := declared[:1]
		if len(short) != 1 {
			t.Fatalf("one-short discovery has %d sites, want 1", len(short))
		}
		siteCount("one site fewer than declared", double, short, 2)
		siteCount("one site more than declared", double, append(slices.Clone(declared), extra), 2)
		siteCount("far from the declared count", double, append(slices.Clone(declared), slices.Repeat([]Site{extra}, 7)...), 2)
		ops, i = copyOperation(t, input, single)
		siteCount("second site on a key without a count", single, append(ops[i].Sites, extra), 1)
	}
	t.Run("conditional-sites", func(t *testing.T) { checkConditionalSites(t, input, policy) })
	t.Run("conflicting-listeners", checkConflictingListeners)
	t.Run("literal-site-examples", func(t *testing.T) {
		fixture := httpInput{
			classes: []byte("[Example]\nGET /single\nGET /double\t2"),
			operations: []Operation{
				{Key: "GET /single", Sites: []Site{{File: "first.go", Line: 4}}},
				{Key: "GET /double", Sites: []Site{{File: "first.go", Line: 6}, {File: "second.go", Line: 9}}},
			},
		}
		policy := Policy{Clauses: []Clause{{Family: "Example"}}}
		checkUnclassified(t, fixture, policy)
		checkMovement(t, fixture, policy)
		checkConditionalSites(t, fixture, policy)
	})
}

type binding struct {
	clause   Clause
	question string
}

func readClassRows(data []byte, policy Policy) (map[string]binding, []string) {
	families := make(map[string]Clause, len(policy.Clauses))
	for _, clause := range policy.Clauses {
		families["["+clause.Family+"]"] = clause
	}
	want := make(map[string]binding)
	var rows []string
	var group binding
	for _, line := range fixtureLines(data) {
		switch {
		case strings.TrimSpace(line) == "", strings.HasPrefix(line, "#"):
			continue
		case strings.HasPrefix(line, "[owner-question "):
			group = binding{question: strings.TrimSuffix(strings.TrimPrefix(line, "[owner-question "), "]")}
		case strings.HasPrefix(line, "["):
			group = binding{clause: families[line]}
		default:
			key, _, _ := strings.Cut(line, "\t")
			want[key] = group
			rows = append(rows, line)
		}
	}
	return want, rows
}

func checkBindings(t censusReporter, count int, result []Classification, assignments map[string]binding) {
	t.Helper()
	seen := make(map[string]bool)
	var ordinary, open bool
	for _, got := range result {
		if seen[got.Key] {
			t.Fatalf("repeated result key %q", got.Key)
		}
		want, ok := assignments[got.Key]
		if !ok {
			t.Fatalf("unexpected result key %q", got.Key)
		}
		if got.Clause != want.clause || got.OwnerQuestion != want.question {
			t.Fatalf("bound policy clause or owner question for %q: got %+v and %q, want %+v and %q", got.Key, got.Clause, got.OwnerQuestion, want.clause, want.question)
		}
		seen[got.Key] = true
		ordinary = ordinary || want.clause.Family != ""
		open = open || want.question != ""
	}
	for key := range assignments {
		if !seen[key] {
			t.Fatalf("missing result key %q", key)
		}
	}
	if len(result) == 0 || len(result) != count {
		t.Fatalf("census classified %d operations, want %d and at least one", len(result), count)
	}
	if !ordinary || !open {
		t.Fatalf("fixture needs assignments bound to a policy clause and an owner question")
	}
}

func exampleKey(t *testing.T, input httpInput, count int) string {
	for _, op := range input.operations {
		if len(op.Sites) == count {
			return op.Key
		}
	}
	fmt.Fprintf(os.Stderr, "NOT RUN %s: no operation with %d registration sites\n", t.Name(), count)
	return ""
}

func TestHTTPSeparatorWidths(t *testing.T) {
	const source = `package sample
func first() { mux.HandleFunc("GET /example", handler) }
func second() { mux.HandleFunc("GET  /example", handler) }
`
	root, routes, err := fixtureRoutes(t, source, routeinventory.ListenerAPI)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := httpOperations(root, routes)
	if err != nil {
		t.Fatal(err)
	}
	policy := Policy{Clauses: []Clause{{Family: "Example"}}}
	_, err = Join(HTTP, ops, policy, httpClasses, []byte("[Example]\nGET /example"))
	expectKind(t, "separator width collision", "duplicate discovery", `operation inventory: duplicate discovered HTTP "GET /example" at registrations.go:2 (first declared at registrations.go:3)`, err)
}

func copyOperation(t censusReporter, input httpInput, key string) ([]Operation, int) {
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
	const source = `package sample
func first() { mux.HandleFunc("GET /example", handler) }
func second() { mux.HandleFunc("GET /example", handler) }
`
	_, _, err := fixtureRoutes(t, source, routeinventory.ListenerHealth)
	expectListenerConflict(t, err)
}

func fixtureRoutes(t *testing.T, source string, second routeinventory.Listener) (string, []routeinventory.Route, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "registrations.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	routes, err := routeinventory.ParseDir(dir, map[string]routeinventory.Listener{"first": routeinventory.ListenerAPI, "second": second})
	return dir, routes, err
}

func expectListenerConflict(t censusReporter, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), `conflicting listeners "api" and "health"`) {
		t.Fatalf("listener conflict: %v", err)
	}
}

type censusReporter interface {
	Helper()
	Fatalf(string, ...any)
}

func expectSiteCount(t censusReporter, assertion, key string, sites []Site, declared int, err error) {
	t.Helper()
	cites := make([]string, len(sites))
	for j, site := range sites {
		cites[j] = fmt.Sprintf("%s:%d", site.File, site.Line)
	}
	expectFailure(t, assertion, fmt.Sprintf("operation inventory: HTTP %q has %d registration sites, http.classes says %d: %s", key, len(sites), declared, strings.Join(cites, ", ")), err)
}

func expectFailure(t censusReporter, assertion, want string, err error) {
	t.Helper()
	var failure *Error
	typed := errors.As(err, &failure)
	if !typed || err.Error() != want {
		t.Fatalf("%s: got %v, want %q", assertion, err, want)
	}
}

func expectKind(t censusReporter, assertion, kind, want string, err error) {
	t.Helper()
	expectFailure(t, assertion, want, err)
	var failure *Error
	errors.As(err, &failure)
	if got := failure.Kind; got != kind {
		t.Fatalf("%s: got error kind %q, want %q", assertion, got, kind)
	}
}

func fixtureLines(data []byte) []string {
	return strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
}

func lineOf(t censusReporter, data []byte, line string) int {
	t.Helper()
	lines := fixtureLines(data)
	i := slices.Index(lines, line)
	if i == -1 || slices.Contains(lines[i+1:], line) {
		t.Fatalf("fixture needs exactly one line %q", line)
	}
	return i + 1
}

func editLine(t censusReporter, data []byte, old, replacement string) []byte {
	t.Helper()
	return editLineAt(t, data, lineOf(t, data, old), old, replacement)
}

func editLineAt(t censusReporter, data []byte, line int, old, replacement string) []byte {
	t.Helper()
	lines := fixtureLines(data)
	if line < 1 || line > len(lines) || lines[line-1] != old {
		t.Fatalf("fixture needs %q at line %d", old, line)
	}
	lines[line-1] = replacement
	return []byte(strings.Join(lines, "\n"))
}
