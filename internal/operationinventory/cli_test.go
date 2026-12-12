package operationinventory

import (
	"fmt"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const cliTestFile = "cmd/witself/main.go"
const cliTestClasses = "internal/operationinventory/testdata/cli.classes"
const cliAuxiliary = "# owner-question U06 — Auxiliary commands.\n[owner-question U06]\n"

func expectCLIQuestion(t censusReporter, operations []Operation, classes string) {
	t.Helper()
	items, err := Join(CLI, operations, Policy{}, cliTestClasses, []byte(cliAuxiliary+classes))
	if err != nil || len(items) == 0 {
		t.Fatalf("CLI binding: got %v, want owner question U06", err)
	}
	for _, item := range items {
		if item.OwnerQuestion != "U06" {
			t.Fatalf("CLI binding: %q bound %q, want U06", item.Key, item.OwnerQuestion)
		}
	}
}

func TestStandaloneCLIBindings(t *testing.T) {
	const source = `package main
func run(args []string) { switch args[0] { case "open", "resume", "close": case "about": } }`
	ops, err := CLIRun(cliTestFile, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	policy := Policy{Clauses: []Clause{{Family: "First"}, {Family: "Second"}}}
	classes := []byte("[First]\nopen\nresume\n[Second]\nclose\n" + cliAuxiliary + "about\n")
	want := map[string]binding{
		"open":   {clause: Clause{Family: "First"}},
		"resume": {clause: Clause{Family: "First"}},
		"close":  {clause: Clause{Family: "Second"}},
		"about":  {question: "U06"},
	}
	if rows, _ := readClassRows(classes, policy); !reflect.DeepEqual(rows, want) {
		t.Fatalf("independent CLI rows: got %v, want %v", rows, want)
	}
	joined, err := Join(CLI, ops, policy, cliTestClasses, classes)
	if err != nil {
		t.Fatal(err)
	}
	checkBindings(t, len(want), joined, want)
}

func TestStandaloneCLIQuestionWitnesses(t *testing.T) {
	const other = "# owner-question U01 — Other.\n[owner-question U01]\n"
	ops := []Operation{
		{Key: "first", Sites: []Site{{File: cliTestFile, Line: 1}}},
		{Key: "last", Sites: []Site{{File: cliTestFile, Line: 2}}},
	}
	for _, row := range []struct {
		name, rows, want string
		ops              []Operation
	}{
		{"empty", "", "CLI binding: got <nil>, want owner question U06", nil},
		{"join_error", "", "CLI binding: got operation inventory: unclassified CLI", ops},
		{"wrong_question", "first\n" + other + "last\n", `CLI binding: "last" bound "U01", want U06`, ops},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := recordCensus(func(r censusReporter) any {
				expectCLIQuestion(r, row.ops, row.rows)
				return nil
			})
			if len(got.fatal) != 1 || !strings.HasPrefix(got.fatal[0], row.want) {
				t.Fatalf("question helper diagnostic: got %v, want %q", got.fatal, row.want)
			}
		})
	}
}

func TestStandaloneCLIRun(t *testing.T) {
	const decl = "func run(args []string)"
	const tag = "switch args[0]"
	const cases = "case \"version\":"
	const source = "package main\n" + decl + " {\n " + tag + " {\n " + cases + "\n }\n}\n"
	for _, row := range []struct{ name, old, replacement, want string }{
		{"exact", cases, `case ` + "`version`" + ":", ""},
		{"other_declaration", decl, "var run int\n" + decl, ""},
		{"other_function", decl, "func preview(args []string) { switch args[0] { case \"noise\": } }\n" + decl, ""},
		{"method", decl, "func (r receiver) run(args []string) { switch args[0] { case \"noise\": } }\n" + decl, ""},
		{"bodyless", decl, decl + "\n" + decl, ""},
		{"other_statement", tag, "if len(args) > 0 { switch args[0] { case \"noise\": } }\n " + tag, ""},
		{"other_tag", tag, "switch unrelated { case \"noise\": }\n " + tag, ""},
		{"untagged", tag, "switch { case true: }\n " + tag, ""},
		{"wrong_name", tag, "switch other[0]", "missing run switch args[0]"},
		{"next_index", tag, "switch args[1]", "missing run switch args[0]"},
		{"far_index", tag, "switch args[200]", "missing run switch args[0]"},
		{"multiple", decl, decl + " { switch args[0] { case \"noise\": } }\n" + decl, "multiple run dispatch switches"},
		{"far_switch_count", tag, strings.Repeat(tag+" { default: }\n ", 17) + tag, "multiple run dispatch switches"},
		{"default_only", cases, "default:", "empty run dispatch switch"},
		{"expression", cases, `case "ver" + "sion":`, "dispatch case is not a string literal"},
		{"integer", cases, "case 0:", "dispatch case is not a string literal"},
	} {
		t.Run(row.name, func(t *testing.T) {
			operations, err := CLIRun(cliTestFile, []byte(strings.Replace(source, row.old, row.replacement, 1)))
			if row.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				expectCLIQuestion(t, operations, "version\n")
			} else if err == nil || err.Error() != row.want {
				t.Fatalf("run switch: got %v, want %q", err, row.want)
			}
		})
	}
	t.Run("duplicate", func(t *testing.T) {
		_, err := CLIRun(cliTestFile, []byte(strings.Replace(source, cases, `case "version", "version":`, 1)))
		expectKind(t, "duplicate spelling", "ambiguous", "operation inventory: ambiguous CLI \"version\" at "+cliTestFile+":4\ninvalid or duplicate dispatch spelling \"\\\"version\\\"\" (first declared at "+cliTestFile+":4)", err)
	})
	t.Run("parse", func(t *testing.T) {
		_, err := CLIRun(cliTestFile, []byte(strings.Replace(source, "package main", "package", 1)))
		if err == nil || err.Error() != cliTestFile+":2:1: expected 'IDENT', found 'func'" {
			t.Fatalf("parse error: got %v", err)
		}
	})
}

func TestStandaloneCLIServiceSwitches(t *testing.T) {
	const function = "memoryCurateAutoService"
	const branch = `switch command { case "start": }`
	const head = "package main\nfunc " + function + "() {\n"
	view := cliView{function: function, prefix: "memory curate auto service", selector: "command", op: token.ILLEGAL}
	for _, row := range []struct {
		name, replacement string
	}{
		{"exact", branch},
		{"missing", ""},
		{"extra", branch + "\n" + branch},
		{"far", strings.Repeat(branch+"\n", 12)},
	} {
		t.Run(row.name, func(t *testing.T) {
			source, err := parseCLI(cliTestFile, []byte(head+branch+"\n"+row.replacement+"\n}"))
			if err != nil {
				t.Fatal(err)
			}
			operations, err := source.verbs(view, source.functions(function)[0])
			if row.name == "exact" {
				if err != nil {
					t.Fatal(err)
				}
				expectCLIQuestion(t, operations, "memory curate auto service start\n")
			} else {
				expectKind(t, "service switch equality", "dispatcher shape", "operation inventory: CLI dispatcher "+function+" requires an acceptance switch and an action switch at "+cliTestFile+":2", err)
			}
		})
	}
}

func TestStandaloneCLIJoinDiagnostics(t *testing.T) {
	const source = "package main\nfunc run(args []string) { switch args[0] { case \"version\": } }"
	operations, err := CLIRun(cliTestFile, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("exact", func(t *testing.T) { expectCLIQuestion(t, operations, "version\n") })
	for _, row := range []struct{ name, edit, kind, want string }{
		{"unknown", "[No standalone family]", "unknown clause", `unknown standalone clause "No standalone family" in ` + cliTestClasses + "\ngroup at " + cliTestClasses + ":2"},
		{"malformed", " version", "assignment row", "malformed CLI assignment at " + cliTestClasses + ":3"},
		{"ambiguous", "version\nversion", "ambiguous", `ambiguous CLI "version" at ` + cliTestClasses + ":4\nfirst declared at " + cliTestClasses + ":3"},
		{"far_site_count", "version\t200", "site count", `CLI "version" has 1 registration sites, ` + cliTestClasses + " says 200: " + cliTestFile + ":2"},
		{"more_declared_sites", "version\t2", "site count", `CLI "version" has 1 registration sites, ` + cliTestClasses + " says 2: " + cliTestFile + ":2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			classes := cliAuxiliary + row.edit
			if row.name == "unknown" {
				classes = strings.Replace(cliAuxiliary+"version", "[owner-question U06]", row.edit, 1)
			}
			_, err := Join(CLI, operations, Policy{}, cliTestClasses, []byte(classes))
			expectKind(t, "CLI assignment", row.kind, "operation inventory: "+row.want, err)
		})
	}
	t.Run("fewer_declared_sites", func(t *testing.T) {
		duplicated := []Operation{{Key: operations[0].Key, Sites: append([]Site{{File: cliTestFile, Line: 1}}, operations[0].Sites...)}}
		_, err := Join(CLI, duplicated, Policy{}, cliTestClasses, []byte(cliAuxiliary+"version"))
		expectKind(t, "CLI site count", "site count", fmt.Sprintf("operation inventory: CLI \"version\" has 2 registration sites, %s says 1: %s:1, %s:2", cliTestClasses, cliTestFile, cliTestFile), err)
	})
}

func TestStandaloneCLIDeclarations(t *testing.T) {
	const file = "cmd/witself/account_route.go"
	const declaration = "func accountRouteCmd() {}\n"
	for _, count := range []int{0, 2, 17} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			_, err := CLIVerbs(func(string) ([]byte, error) {
				return []byte("package main\n" + strings.Repeat(declaration, count)), nil
			})
			expectKind(t, "dispatcher declaration equality", "dispatcher declaration", fmt.Sprintf("operation inventory: CLI dispatcher accountRouteCmd has %d declarations in %s, want one", count, file), err)
		})
	}
	t.Run("read_error", func(t *testing.T) {
		for _, row := range []struct {
			name string
			data []byte
		}{
			{"nil", nil},
			{"empty", []byte{}},
			{"partial", []byte("package main")},
		} {
			t.Run(row.name, func(t *testing.T) {
				want := fmt.Errorf("CLI source unavailable")
				read := func(string) ([]byte, error) { return row.data, want }
				_, viewErr := CLIVerbs(read)
				_, scanErr := CLIDispatchers(read, []string{file})
				if viewErr != want || scanErr != want {
					t.Fatalf("CLI read error: got %v and %v, want %v", viewErr, scanErr, want)
				}
			})
		}
	})
	t.Run("parse_error", func(t *testing.T) {
		read := func(string) ([]byte, error) { return []byte("package"), nil }
		_, viewErr := CLIVerbs(read)
		_, scanErr := CLIDispatchers(read, []string{file})
		want := file + ":1:8: expected 'IDENT', found 'EOF'"
		if fmt.Sprint(viewErr) != want || fmt.Sprint(scanErr) != want {
			t.Fatalf("CLI parse error: got %v and %v, want %s", viewErr, scanErr, want)
		}
	})
}

func TestStandaloneCLIDeclarationKinds(t *testing.T) {
	for _, row := range []struct{ name, other string }{
		{"variable", "var dispatch int"},
		{"bodyless", "func dispatch()"},
	} {
		t.Run(row.name, func(t *testing.T) {
			source, err := parseCLI(cliTestFile, []byte("package main\n"+row.other+"\nfunc dispatch() {}"))
			if err != nil {
				t.Fatal(err)
			}
			if got := len(source.functions("dispatch")); got != 1 {
				t.Fatalf("concrete dispatcher declarations: got %d, want one", got)
			}
		})
	}
}

func TestStandaloneCLISourceCache(t *testing.T) {
	calls := make(map[string]int)
	_, err := CLIVerbs(func(file string) ([]byte, error) {
		calls[file]++
		return os.ReadFile(filepath.Join("../..", filepath.FromSlash(file)))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range cliViews {
		file := "cmd/witself/" + view.file
		if got := calls[file]; got != 1 {
			t.Fatalf("dispatcher source reads for %s: got %d, want one", file, got)
		}
	}
}

func TestStandaloneCLIViewWitnesses(t *testing.T) {
	compare := cliView{function: "probe", selector: "op", op: token.EQL}
	scoped := cliView{function: "probe", selector: "op", scope: "ready"}
	route := cliView{function: "accountRouteCmd", selector: "args[0]", op: token.NEQ}
	for _, row := range []struct {
		name, body string
		view       cliView
	}{
		{"scope_last", `noise(); if ready { switch op { case "show": } }`, scoped},
		{"scope_unrelated", `{ switch op { case "noise": } }; if ready { switch op { case "show": } }`, scoped},
		{"phase_statement", `if args[0] != "show" {}; var acct string; if verb == "noise" {}; acct = ""; if verb == "show" {}`, route},
		{"return_comparison", `return op == "show"`, compare},
		{"nonbinary_condition", `if ready {}; return op == "show"`, compare},
		{"wrong_operator", `if op != "noise" {}; return op == "show"`, compare},
		{"equality_conjunction", `if op == "noise" && op == "other" {}; return op == "show"`, compare},
	} {
		t.Run(row.name, func(t *testing.T) {
			source, err := parseCLI(cliTestFile, []byte("package main\nfunc "+row.view.function+"() { "+row.body+" }"))
			if err != nil {
				t.Fatal(err)
			}
			ops, err := source.verbs(row.view, source.functions(row.view.function)[0])
			if err != nil || !slices.EqualFunc(ops, []string{"show"}, func(op Operation, key string) bool { return op.Key == key }) {
				t.Fatalf("CLI view keys: got %v and %v, want [show]", ops, err)
			}
		})
	}
}

func TestStandaloneCLIMirrorErrors(t *testing.T) {
	for _, row := range []struct {
		name, accept, act string
		line              int
	}{
		{"acceptance", "computed", `"show"`, 3},
		{"action", `"show"`, "computed", 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			view := cliView{function: "managedHooksCmd", selector: "args[0]", op: token.NEQ}
			source, err := parseCLI(cliTestFile, []byte("package main\nfunc managedHooksCmd() {\nif args[0] != "+row.accept+" {}\nswitch action { case "+row.act+": }\n}"))
			if err != nil {
				t.Fatal(err)
			}
			_, err = source.verbs(view, source.functions(view.function)[0])
			expectKind(t, "mirror operand error", "dispatcher shape", fmt.Sprintf("operation inventory: CLI dispatcher managedHooksCmd declares a nonliteral verb at %s:%d", cliTestFile, row.line), err)
		})
	}
}

func TestStandaloneCLIDispatchShapes(t *testing.T) {
	for _, row := range []struct {
		name, source string
		want         bool
	}{
		{"switch", `() { if ready { switch args[2] { case "--skip", "choice": } } }`, true},
		{"later_switch", `() { switch args[0] { case "--skip": }; switch args[1] { case "choice": } }`, true},
		{"equality", `() { if args[0] == "choice" {} }`, true},
		{"reversed_inequality", `() { if "choice" != args[0] {} }`, true},
		{"alias", `() { ignored, op := other, args[1]; switch op { case "choice": } }`, true},
		{"trimmed_alias", `() { op := strings.TrimSpace(args[0]); if op == "choice" {} }`, true},
		{"initializer", `() { var op = args[0]; if op != "choice" {} }`, true},
		{"scalar_predicate", `(op string) bool { return op == "choice" }`, true},
		{"flags", `() { switch args[0] { case "--help": }; if args[1] == "-h" {} }`, false},
		{"empty", `() { if args[0] == "" {} }`, false},
		{"other_index", `() { if args[i] == "choice" || args["0"] == "choice" {} }`, false},
		{"other_operand", `() { if items[0] == "choice" || op == "choice" || args() == "choice" || "choice" == items[0] {} }`, false},
		{"other_op", `() { if args[0] < "choice" {} }`, false},
		{"non_string", `() { switch args[0] { case 1, 'x', ready: }; if args[0] == ready || ready == args[0] {} }`, false},
		{"tagless", `() { switch { case "choice": } }`, false},
		{"other_initializer", `() { var op = items[0]; if op == "choice" {} }`, false},
		{"other_assignment", `() { target.op = args[0]; op := items[0]; if op == "choice" {} }`, false},
		{"other_transform", `() { op := strings.ToLower(args[0]); if op == "choice" {} }`, false},
		{"other_arity", `() { op := strings.TrimSpace(args[0], args[1]); if op == "choice" {} }`, false},
		{"unbalanced_assign", `() { op := other, args[0]; if op == "choice" {} }`, false},
		{"unbalanced_init", `() { var op = other, args[0]; if op == "choice" {} }`, false},
		{"other_scalar", `(op int) bool { return op == "choice" }`, false},
		{"other_result", `(op string) int { if op == "choice" {} }`, false},
		{"multiple_params", `(op, other string) bool { return op == "choice" }`, false},
		{"multiple_param_fields", `(op string, n int) bool { return op == "choice" }`, false},
		{"multiple_results", `(op string) (bool, bool) { return op == "choice", false }`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			source, err := parseCLI(cliTestFile, []byte("package main\nfunc probe"+row.source))
			if err != nil {
				t.Fatal(err)
			}
			if got := cliDispatches(source.functions("probe")[0]); got != row.want {
				t.Fatalf("dispatch shape discovered = %t, want %t", got, row.want)
			}
		})
	}
}

func TestStandaloneCLIDispatchRegistry(t *testing.T) {
	const dir = "cmd/witself/"
	first := cliDispatchID{"first.go", "entry"}
	second := cliDispatchID{"second.go", "entry"}
	discovered := []CLIDispatcher{{"entry", Site{File: dir + "second.go", Line: 3}}}
	for _, row := range []struct {
		name       string
		listed     cliDispatchID
		exclusions []cliDispatchID
		kind, want string
	}{
		{"unlisted", first, nil, "unlisted dispatcher", "unlisted CLI dispatcher entry at cmd/witself/second.go:3\noperation inventory: CLI dispatcher entry in cmd/witself/first.go has no recognized dispatch"},
		{"stale", second, []cliDispatchID{first}, "stale dispatcher exclusion", "stale CLI dispatcher exclusion for entry in cmd/witself/first.go"},
		{"overlap", second, []cliDispatchID{second}, "overlapping dispatcher", "CLI dispatcher entry in cmd/witself/second.go is both listed and excluded"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := checkCLIDispatchers(dir, discovered, []cliDispatchID{row.listed}, row.exclusions)
			expectKind(t, "dispatcher registry", row.kind, "operation inventory: "+row.want, err)
		})
	}
}
