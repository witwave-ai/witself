package operationinventory

import (
	"fmt"
	"go/token"
	"strings"
	"testing"
)

const cliTestFile = "cmd/witself/main.go"
const cliTestClasses = "internal/operationinventory/testdata/cli.classes"
const cliAuxiliary = "# owner-question U06 — Auxiliary commands.\n[owner-question U06]\n"

func expectCLIQuestion(t *testing.T, operations []Operation, classes string) {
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
		want := fmt.Errorf("CLI source unavailable")
		_, err := CLIVerbs(func(string) ([]byte, error) { return nil, want })
		if err != want {
			t.Fatalf("CLI read error: got %v, want %v", err, want)
		}
	})
	t.Run("parse_error", func(t *testing.T) {
		_, err := CLIVerbs(func(string) ([]byte, error) { return []byte("package"), nil })
		if err == nil || err.Error() != file+":1:8: expected 'IDENT', found 'EOF'" {
			t.Fatalf("CLI parse error: got %v", err)
		}
	})
}
