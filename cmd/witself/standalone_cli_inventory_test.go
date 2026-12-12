package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/operationinventory"
)

func TestStandaloneCLIOperations(t *testing.T) {
	const root = "../.."
	const mainFile = "cmd/witself/main.go"
	const routeFile = "cmd/witself/account_route.go"
	const checkpointFile = "cmd/witself/local_checkpoint_command.go"
	const generationFile = "cmd/witself/password.go"
	const recordsFile = "cmd/witself/secret.go"
	const assignments = "internal/operationinventory/testdata/cli.classes"
	const version = `case "version", "--version", "-v":`
	const export = "\tcase \"export\":\n\t\treturn exportCmd(args[1:])\n"
	const routeSet = `args[0] != "set"`
	const checkpointCreate = `op == "create"`
	const accountFamily = "Account console/access/inventory"
	const revokeCase = "\tcase \"revoke\":\n\t\treturn tokenRevoke(args[1:])\n"
	const generateGuard = `if len(args) == 0 || args[0] != "generate" {`
	const searchCase = "\tcase \"list\", \"search\":\n\t\treturn secretList(args[0], args[1:])\n"

	policy, err := operationinventory.ReadPolicy(root)
	if err != nil {
		t.Fatal(err)
	}
	read := func(file string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	}
	result := func(read func(string) ([]byte, error)) ([]operationinventory.Classification, error) {
		source, err := read(mainFile)
		if err != nil {
			return nil, err
		}
		top, err := operationinventory.CLIRun(mainFile, source)
		if err != nil {
			return nil, err
		}
		verbs, err := operationinventory.CLIVerbs(read)
		if err != nil {
			return nil, err
		}
		data, err := read(assignments)
		if err != nil {
			return nil, err
		}
		return operationinventory.Join(operationinventory.CLI, append(top, verbs...), policy, assignments, data)
	}
	editSource := func(t *testing.T, file, old, replacement string) (func(string) ([]byte, error), int) {
		t.Helper()
		source, err := read(file)
		if err != nil {
			t.Fatal(err)
		}
		line := cliSourceLine(t, string(source), old)
		text := string(source)
		if strings.Contains(text, "\r\n") {
			old = strings.ReplaceAll(old, "\n", "\r\n")
			replacement = strings.ReplaceAll(replacement, "\n", "\r\n")
		}
		before, after, found := strings.Cut(text, old)
		if !found {
			t.Fatal("source edit did not match original line endings")
		}
		edited := []byte(before + replacement + after)
		return func(path string) ([]byte, error) {
			if path == file {
				return edited, nil
			}
			return read(path)
		}, line
	}
	edit := func(t *testing.T, file, old, replacement string) ([]operationinventory.Classification, int, error) {
		input, line := editSource(t, file, old, replacement)
		joined, err := result(input)
		return joined, line, err
	}
	healthy := func(t *testing.T) []operationinventory.Classification {
		t.Helper()
		joined, err := result(read)
		if err != nil || len(joined) == 0 {
			t.Fatalf("healthy CLI inventory: %v", err)
		}
		return joined
	}
	t.Run("healthy", func(t *testing.T) {
		joined := healthy(t)
		data, err := read(assignments)
		if err != nil {
			t.Fatal(err)
		}
		want := cliAssignmentGroups(t, data)
		for _, item := range joined {
			group := cliJoinedGroup(item)
			if expected, ok := want[item.Key]; !ok || group != expected {
				t.Fatalf("independent CLI binding for %q: got %q, want %q (assigned: %t)", item.Key, group, expected, ok)
			}
			delete(want, item.Key)
		}
		if len(want) != 0 {
			t.Fatalf("unmatched independent CLI assignments: %v", want)
		}
	})
	t.Run("child-bindings", func(t *testing.T) {
		data, err := read(assignments)
		if err != nil {
			t.Fatal(err)
		}
		groups := cliAssignmentGroups(t, data)
		t.Run("assignments", func(t *testing.T) {
			if err := cliCheckChildGroups(groups); err != nil {
				t.Fatalf("independent child assignments: %v", err)
			}
		})
		joinedGroups := func(t *testing.T) map[string]string {
			joined := make(map[string]string)
			for _, item := range healthy(t) {
				if _, ok := joined[item.Key]; ok {
					t.Fatalf("repeated joined CLI key %q", item.Key)
				}
				joined[item.Key] = cliJoinedGroup(item)
			}
			return joined
		}
		t.Run("joined", func(t *testing.T) {
			joined := joinedGroups(t)
			if err := cliCheckChildGroups(joined); err != nil {
				t.Fatalf("joined child bindings: %v", err)
			}
		})
		for _, row := range []struct {
			name, remove, add, group, want string
		}{
			{name: "missing", remove: "secret search", want: `missing CLI key "secret search"`},
			{name: "extra", add: "secret preview", group: "Vault/sealed data", want: `unexpected CLI key "secret preview"`},
			{name: "wrong-group", add: "secret search", group: "owner-question U06", want: `CLI key "secret search" bound "owner-question U06", want "Vault/sealed data"`},
			{name: "substitution", remove: "secret search", add: "secret preview", group: "Vault/sealed data", want: `missing CLI key "secret search"`},
		} {
			t.Run(row.name, func(t *testing.T) {
				edited := maps.Clone(groups)
				delete(edited, row.remove)
				if row.add != "" {
					edited[row.add] = row.group
				}
				if err := cliCheckChildGroups(edited); err == nil || err.Error() != row.want {
					t.Fatalf("child binding comparison: got %v, want %q", err, row.want)
				}
			})
		}
		checkCases := func(t *testing.T, base map[string]string) {
			const sealed = "Vault/sealed data"
			const auxiliary = "owner-question U06"
			const local = "Local status"
			for _, row := range []struct {
				name, key, group, want string
			}{
				{"missing-parent", "password", "", `missing CLI key "password"`},
				{"missing-child", "secret search", "", `missing CLI key "secret search"`},
				{"missing-last", "token revoke", "", `missing CLI key "token revoke"`},
				{"records-to-auxiliary", "secret search", auxiliary, `CLI key "secret search" bound "owner-question U06", want "Vault/sealed data"`},
				{"records-to-local", "secret search", local, `CLI key "secret search" bound "Local status", want "Vault/sealed data"`},
				{"generator-to-sealed", "password generate", sealed, `CLI key "password generate" bound "Vault/sealed data", want "owner-question U06"`},
				{"generator-to-local", "password generate", local, `CLI key "password generate" bound "Local status", want "owner-question U06"`},
				{"issuer-to-sealed", "token revoke", sealed, `CLI key "token revoke" bound "Vault/sealed data", want "owner-question U06"`},
				{"issuer-to-local", "token revoke", local, `CLI key "token revoke" bound "Local status", want "owner-question U06"`},
				{"extra-sibling", "secret preview", sealed, `unexpected CLI key "secret preview"`},
				{"extra-direct-child", "token preview", auxiliary, `unexpected CLI key "token preview"`},
				{"extra-deeper", "secret list preview", sealed, `unexpected CLI key "secret list preview"`},
				{"extra-deeper-auxiliary", "token revoke preview", auxiliary, `unexpected CLI key "token revoke preview"`},
			} {
				t.Run(row.name, func(t *testing.T) {
					edited := maps.Clone(base)
					if row.group == "" {
						delete(edited, row.key)
					} else {
						edited[row.key] = row.group
					}
					if err := cliCheckChildGroups(edited); err == nil || err.Error() != row.want {
						t.Fatalf("child binding comparison: got %v, want %q", err, row.want)
					}
				})
			}
		}
		t.Run("assignments-cases", func(t *testing.T) {
			checkCases(t, groups)
		})
		t.Run("joined-cases", func(t *testing.T) {
			checkCases(t, joinedGroups(t))
		})
	})
	t.Run("edit-source-bytes", func(t *testing.T) {
		const file = "edit-sample.go"
		const other = "edit-other.go"
		const otherSource = "package other\r\n\r\n"
		const old = "func old() {\n\toldCall()\n}\n"
		const replacement = "func changed() {\n\tfirst()\n\tsecond()\n}\n"
		for _, style := range []struct {
			name, source, substituted, removed string
		}{
			{
				name:        "LF",
				source:      "package sample\n\nfunc old() {\n\toldCall()\n}\n\nfunc tail() {\n\ttailCall()\n}\n",
				substituted: "package sample\n\nfunc changed() {\n\tfirst()\n\tsecond()\n}\n\nfunc tail() {\n\ttailCall()\n}\n",
				removed:     "package sample\n\n\nfunc tail() {\n\ttailCall()\n}\n",
			},
			{
				name:        "CRLF",
				source:      "package sample\r\n\r\nfunc old() {\r\n\toldCall()\r\n}\r\n\r\nfunc tail() {\r\n\ttailCall()\r\n}\r\n",
				substituted: "package sample\r\n\r\nfunc changed() {\r\n\tfirst()\r\n\tsecond()\r\n}\r\n\r\nfunc tail() {\r\n\ttailCall()\r\n}\r\n",
				removed:     "package sample\r\n\r\n\r\nfunc tail() {\r\n\ttailCall()\r\n}\r\n",
			},
		} {
			t.Run(style.name, func(t *testing.T) {
				originalRead := read
				t.Cleanup(func() { read = originalRead })
				read = func(path string) ([]byte, error) {
					switch path {
					case file:
						return []byte(style.source), nil
					case other:
						return []byte(otherSource), nil
					default:
						return originalRead(path)
					}
				}
				for _, row := range []struct {
					name, replacement, want string
				}{
					{"substitution", replacement, style.substituted},
					{"removal", "", style.removed},
				} {
					t.Run(row.name, func(t *testing.T) {
						input, line := editSource(t, file, old, row.replacement)
						if line != 3 {
							t.Errorf("source edit anchor line: got %d, want 3", line)
						}
						got, err := input(file)
						if err != nil || string(got) != row.want {
							t.Errorf("source edit bytes: got %q with %v, want %q", got, err, row.want)
						}
						unrelated, err := input(other)
						if err != nil || string(unrelated) != otherSource {
							t.Errorf("unrelated source bytes: got %q with %v, want %q", unrelated, err, otherSource)
						}
					})
				}
			})
		}
	})
	for _, row := range []struct {
		name, file, old, replacement, declaration, diagnostic string
	}{
		{
			"switch-selector", "cmd/witself/billing.go", "switch args[0] {", "switch args[1] {",
			"func billingCmd(args []string) int {",
			`operation inventory: CLI dispatcher billingCmd found no verbs for prefix "billing" and selector "args[0]" at %s:%d`,
		},
		{
			"missing-scope", "cmd/witself/memory_vector.go", `if args[0] == "profile" {`, `if (args[0] == "profile") {`,
			"func memoryVector(args []string) int {",
			`operation inventory: CLI dispatcher memoryVector found no verbs for prefix "memory vector profile" and selector "args[1]" at %s:%d`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			input, _ := editSource(t, row.file, row.old, row.replacement)
			source, err := input(row.file)
			if err != nil {
				t.Fatal(err)
			}
			line := cliSourceLine(t, string(source), row.declaration)
			_, err = operationinventory.CLIVerbs(input)
			cliFailure(t, "empty manifest row diagnostic", "empty dispatcher row", fmt.Sprintf(row.diagnostic, row.file, line), err)
		})
	}
	for _, row := range []struct {
		name, file, old, replacement, added, removed string
	}{
		{"issuer-add", mainFile, revokeCase, strings.Replace(revokeCase, `"revoke"`, `"revoke", "preview"`, 1), "token preview", ""},
		{"issuer-remove", mainFile, revokeCase, "", "", "token revoke"},
		{"issuer-rename", mainFile, revokeCase, strings.Replace(revokeCase, `"revoke"`, `"inspect"`, 1), "token inspect", "token revoke"},
		{"generator-add", generationFile, generateGuard, `if len(args) == 0 || (args[0] != "generate" && args[0] != "preview") {`, "password preview", ""},
		{"generator-remove", generationFile, generateGuard, `if len(args) == 0 {`, "", "password generate"},
		{"generator-rename", generationFile, generateGuard, `if len(args) == 0 || args[0] != "inspect" {`, "password inspect", "password generate"},
		{"records-add", recordsFile, searchCase, strings.Replace(searchCase, `"search"`, `"search", "preview"`, 1), "secret preview", ""},
		{"records-remove", recordsFile, searchCase, strings.Replace(searchCase, `, "search"`, "", 1), "", "secret search"},
		{"records-rename", recordsFile, searchCase, strings.Replace(searchCase, `"search"`, `"inspect"`, 1), "secret inspect", "secret search"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input, line := editSource(t, row.file, row.old, row.replacement)
			_, err := result(input)
			if row.name == "generator-remove" {
				source, readErr := input(row.file)
				if readErr != nil {
					t.Fatal(readErr)
				}
				declarationLine := cliSourceLine(t, string(source), "func passwordCmd(args []string) int {")
				cliFailure(t, "empty manifest row diagnostic", "empty dispatcher row", fmt.Sprintf(
					`operation inventory: CLI dispatcher passwordCmd found no verbs for prefix "password" and selector "args[0]" at %s:%d`,
					generationFile, declarationLine), err)
				return
			}
			if row.added == "" {
				data, readErr := read(assignments)
				if readErr != nil {
					t.Fatal(readErr)
				}
				assignmentLine := cliSourceLine(t, string(data), "\n"+row.removed+"\n") + 1
				cliFailure(t, "child removal diagnostic", "stale", fmt.Sprintf("operation inventory: stale CLI assignment %q in %s\nassignment at %s:%d",
					row.removed, assignments, assignments, assignmentLine), err)
				return
			}
			cliFailure(t, "child addition or rename diagnostic", "unclassified", fmt.Sprintf("operation inventory: unclassified CLI %q at %s:%d",
				row.added, row.file, line), err)
			if row.removed != "" {
				// Join reports the new unclassified key before it checks for stale rows.
				verbs, readErr := operationinventory.CLIVerbs(input)
				if readErr != nil {
					t.Fatal(readErr)
				}
				for _, verb := range verbs {
					if verb.Key == row.removed {
						t.Fatalf("renamed dispatcher still discovers %q", row.removed)
					}
				}
			}
		})
	}
	t.Run("dispatchers", func(t *testing.T) {
		const dir = "cmd/witself"
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatal(err)
		}
		var files []string
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
				files = append(files, dir+"/"+name)
			}
		}
		t.Run("healthy", func(t *testing.T) {
			if _, err := operationinventory.CLIDispatchers(read, files); err != nil {
				t.Fatalf("registered CLI dispatchers: %v", err)
			}
		})
		for _, row := range []struct {
			name, file, old, replacement string
		}{
			{"switch", mainFile, "func run(", "func preview(args []string) { switch args[0] { case \"first\", \"second\": } }\nfunc run("},
			{"comparisons", mainFile, "func run(", "func preview(args []string) bool { return args[0] == \"first\" || args[0] != \"second\" }\nfunc run("},
			{"flag_only", mainFile, "func run(", `func preview(args []string) bool { return args[0] == "--help" }
func (receiver) previewMethod(args []string) { switch args[0] { case "choice": } }
func previewBodyless(args []string)
var previewValue = func(args []string) { switch args[0] { case "choice": } }
func run(`},
			{"renamed", "cmd/witself/memory_vector.go", "func memoryVector(", "func preview("},
		} {
			t.Run(row.name, func(t *testing.T) {
				input, line := editSource(t, row.file, row.old, row.replacement)
				_, err := operationinventory.CLIDispatchers(input, files)
				if row.name == "flag_only" {
					if err != nil {
						t.Fatalf("flag-only function: %v", err)
					}
					return
				}
				want := fmt.Sprintf("operation inventory: unlisted CLI dispatcher preview at %s:%d", row.file, line)
				cliFailure(t, "dispatcher discovery", "unlisted dispatcher", want, err)
				if row.name == "renamed" {
					if strings.Count(err.Error(), "CLI dispatcher memoryVector in "+row.file+" has no recognized dispatch") != 1 {
						t.Fatalf("renamed dispatcher coverage: %v", err)
					}
					_, err = operationinventory.CLIVerbs(input)
					want := "operation inventory: CLI dispatcher memoryVector has 0 declarations in " + row.file + ", want one"
					cliFailure(t, "old manifest declaration", "dispatcher declaration", want, err)
				}
			})
		}
	})
	t.Run("route", func(t *testing.T) {
		joined := healthy(t)
		for _, verb := range []string{"show", "set", "clear"} {
			cliBinding(t, joined, "account route "+verb, accountFamily, "")
		}
	})
	t.Run("refinement", func(t *testing.T) {
		joined := healthy(t)
		cliBinding(t, joined, "local checkpoint create", "", "U04")
		cliBinding(t, joined, "memory curate auto service start", "", "U04")
	})
	t.Run("alias", func(t *testing.T) {
		joined := healthy(t)
		for _, key := range []string{"version", "--version", "-v"} {
			cliBinding(t, joined, key, "", "U06")
		}
		for _, alias := range []string{"ver", "report-build-metadata"} {
			t.Run(alias, func(t *testing.T) {
				_, line, err := edit(t, mainFile, version, strings.TrimSuffix(version, ":")+fmt.Sprintf(", %q:", alias))
				cliFailure(t, "missing assignment", "unclassified", fmt.Sprintf("operation inventory: unclassified CLI %q at %s:%d", alias, mainFile, line), err)
			})
		}
	})
	t.Run("disappeared", func(t *testing.T) {
		t.Run("removed", func(t *testing.T) {
			_, _, err := edit(t, mainFile, export, "")
			data, readErr := read(assignments)
			if readErr != nil {
				t.Fatal(readErr)
			}
			line := cliSourceLine(t, string(data), "\nexport\n") + 1
			cliFailure(t, "stale assignment", "stale", fmt.Sprintf("operation inventory: stale CLI assignment \"export\" in %s\nassignment at %s:%d", assignments, assignments, line), err)
		})
		t.Run("moved", func(t *testing.T) {
			joined, line, err := edit(t, mainFile, export, "//line virtual.go:99\n"+export)
			if err != nil {
				t.Fatal(err)
			}
			got := cliBinding(t, joined, "export", "", "U05")
			if got != (operationinventory.Site{File: mainFile, Line: line + 1}) {
				t.Fatalf("moved export cites %v, want %s:%d", got, mainFile, line+1)
			}
		})
		t.Run("far", func(t *testing.T) {
			_, line, err := edit(t, mainFile, export, strings.Replace(export, `"export"`, `"write-portable-archive"`, 1))
			cliFailure(t, "far spelling", "unclassified", fmt.Sprintf("operation inventory: unclassified CLI \"write-portable-archive\" at %s:%d", mainFile, line), err)
		})
	})
	t.Run("route-verb", func(t *testing.T) {
		source, err := read(routeFile)
		if err != nil {
			t.Fatal(err)
		}
		actionLine := cliSourceLine(t, string(source), "if verb == \"set\" {\n\t\troute =")
		stale := fmt.Sprintf("\nstale CLI verb \"account route set\" at %s:%d", routeFile, actionLine)
		allStale := fmt.Sprintf("\nstale CLI verb \"account route show\" at %s:%d%s\nstale CLI verb \"account route clear\" at %s:%d",
			routeFile, cliSourceLine(t, string(source), `if verb == "show"`), stale,
			routeFile, cliSourceLine(t, string(source), `if verb == "clear"`))
		for _, row := range []struct{ name, old, replacement, missing, extra string }{
			{"renamed", routeSet, `args[0] != "update"`, stale, "update"},
			{"missing-only", routeSet + " && ", "", stale, ""},
			{"extra-only", routeSet, routeSet + ` && args[0] != "setup"`, "", "setup"},
			{"far", routeSet, `args[0] != "replace-endpoint-configuration"`, stale, "replace-endpoint-configuration"},
			{"disjunction", routeSet + " &&", routeSet + " ||", allStale, ""},
			{"nonverb-left", `args[0] != "show"`, "len(args) > 10", allStale, ""},
			{"nonverb-right", `args[0] != "clear"`, "len(args) > 10", allStale, ""},
		} {
			t.Run(row.name, func(t *testing.T) {
				_, line, err := edit(t, routeFile, row.old, row.replacement)
				want := "operation inventory: CLI dispatcher accountRouteCmd acceptance differs from its actions" + row.missing
				if row.extra != "" {
					want += fmt.Sprintf("\nunclassified CLI %q at %s:%d", "account route "+row.extra, routeFile, line)
				}
				cliFailure(t, "route vocabulary", "dispatcher vocabulary", want, err)
			})
		}
	})
	t.Run("verb-scope", func(t *testing.T) {
		t.Run("computed", func(t *testing.T) {
			_, line, err := edit(t, checkpointFile, checkpointCreate, `op == ("cre" + "ate")`)
			cliFailure(t, "verb scope", "dispatcher shape", fmt.Sprintf("operation inventory: CLI dispatcher localCheckpointVerb declares a nonliteral verb at %s:%d", checkpointFile, line), err)
		})
		t.Run("unrelated", func(t *testing.T) {
			const before = "return " + checkpointCreate
			const after = "if len(op) == 0 { if op == \"noise\" { return false } }\n\t" + before
			joined, _, err := edit(t, checkpointFile, before, after)
			if err != nil {
				t.Fatal(err)
			}
			cliBinding(t, joined, "local checkpoint create", "", "U04")
		})
	})
	t.Run("separator_in_part", func(t *testing.T) {
		joined := healthy(t)
		cliBinding(t, joined, "version", "", "U06")
		cliBinding(t, joined, "local checkpoint create", "", "U04")
		for _, row := range []struct{ name, file, old, format, part string }{
			{"top", mainFile, `"version", "--version"`, "%q", "version next"},
			{"verb", checkpointFile, checkpointCreate, "op == %q", "create next"},
			{"empty", mainFile, `"version", "--version"`, "%q", ""},
			{"unicode", mainFile, `"version", "--version"`, "%q", "version\u00a0next"},
		} {
			t.Run(row.name, func(t *testing.T) {
				quoted := fmt.Sprintf("%q", row.part)
				_, line, err := edit(t, row.file, row.old, fmt.Sprintf(row.format, row.part))
				want := fmt.Sprintf("operation inventory: CLI dispatch part %q is empty or contains whitespace at %s:%d\ninvalid or duplicate dispatch spelling %q", row.part, row.file, line, quoted)
				cliFailure(t, "separator in CLI part", "separator in part", want, err)
			})
		}
	})
}

func TestStandaloneCLIMarkerCRLF(t *testing.T) {
	doc, sources := commandSurfaceInputs(t)
	doc = strings.ReplaceAll(doc, "\n", "\r\n")
	if err := checkCommandSurfaceMarkers(doc, sources); err != nil {
		t.Fatalf("CRLF command markers: %v", err)
	}
}

type cliReporter interface {
	Helper()
	Fatalf(string, ...any)
}

func cliAssignmentGroups(t cliReporter, data []byte) map[string]string {
	t.Helper()
	groups := make(map[string]string)
	var group string
	for _, row := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		switch {
		case strings.TrimSpace(row) == "", strings.HasPrefix(row, "#"):
		case strings.HasPrefix(row, "["):
			group = strings.Trim(row, "[]")
		default:
			key, _, _ := strings.Cut(row, "\t")
			if _, ok := groups[key]; ok {
				t.Fatalf("repeated independent CLI assignment %q", key)
			}
			groups[key] = group
		}
	}
	return groups
}

func cliJoinedGroup(item operationinventory.Classification) string {
	if item.OwnerQuestion != "" {
		return item.Clause.Family + "owner-question " + item.OwnerQuestion
	}
	return item.Clause.Family
}

func cliCheckChildGroups(groups map[string]string) error {
	const sealed = "Vault/sealed data"
	const auxiliary = "owner-question U06"
	want := map[string]string{
		"secret":         sealed,
		"secret archive": sealed, "secret create": sealed, "secret delete": sealed,
		"secret list": sealed, "secret restore": sealed, "secret reveal": sealed,
		"secret search": sealed, "secret show": sealed, "secret status": sealed,
		"password": auxiliary, "password generate": auxiliary,
		"token": auxiliary, "token create": auxiliary, "token revoke": auxiliary,
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		group, ok := groups[key]
		if !ok {
			return fmt.Errorf("missing CLI key %q", key)
		}
		if group != want[key] {
			return fmt.Errorf("CLI key %q bound %q, want %q", key, group, want[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		parent, _, _ := strings.Cut(key, " ")
		if _, scoped := want[parent]; scoped {
			if _, ok := want[key]; !ok {
				return fmt.Errorf("unexpected CLI key %q", key)
			}
		}
	}
	return nil
}

func cliSourceLine(t cliReporter, source, text string) int {
	t.Helper()
	before, after, found := strings.Cut(strings.ReplaceAll(source, "\r\n", "\n"), text)
	if !found || strings.Contains(after, text) {
		t.Fatalf("source edit must match exactly once")
	}
	return strings.Count(before, "\n") + 1
}

func cliBinding(t cliReporter, joined []operationinventory.Classification, key, family, question string) operationinventory.Site {
	t.Helper()
	for _, item := range joined {
		if item.Key == key && item.Clause.Family == family && item.OwnerQuestion == question {
			return item.Sites[0]
		}
	}
	t.Fatalf("%q did not bind family %q and question %q", key, family, question)
	return operationinventory.Site{}
}

func cliFailure(t cliReporter, assertion, kind, want string, err error) {
	t.Helper()
	var typed *operationinventory.Error
	if !errors.As(err, &typed) || typed.Kind != kind || typed.Error() != want {
		t.Fatalf("%s: want %s %q, got %v", assertion, kind, want, err)
	}
}

type cliRecording struct{ failure string }

func (*cliRecording) Helper()                             {}
func (r *cliRecording) Fatalf(format string, args ...any) { r.failure = fmt.Sprintf(format, args...) }

func TestStandaloneCLIHelperWitnesses(t *testing.T) {
	t.Run("assignment-rows", func(t *testing.T) {
		const header = "[Vault/sealed data]\n"
		for _, row := range []struct {
			name, rows, want string
		}{
			{"distinct", "secret list\nsecret search\n", ""},
			{"repeated", "secret search\nsecret search\n", `repeated independent CLI assignment "secret search"`},
		} {
			t.Run(row.name, func(t *testing.T) {
				var recorded cliRecording
				groups := cliAssignmentGroups(&recorded, []byte(header+row.rows))
				if recorded.failure != row.want {
					t.Fatalf("independent assignment diagnostic: got %q, want %q", recorded.failure, row.want)
				}
				if row.want == "" && !maps.Equal(groups, map[string]string{
					"secret list": "Vault/sealed data", "secret search": "Vault/sealed data",
				}) {
					t.Errorf("independent assignment groups: got %v, want both distinct rows in Vault/sealed data", groups)
				}
			})
		}
	})
	var got cliRecording
	for _, source := range []string{"unmatched", "hit\nhit"} {
		got.failure = ""
		cliSourceLine(&got, source, "hit")
		if got.failure == "" {
			t.Errorf("source-line helper accepted %q without a unique anchor", source)
		}
	}
	joined := []operationinventory.Classification{{
		Operation: operationinventory.Operation{Key: "sample", Sites: []operationinventory.Site{{File: "sample.go", Line: 1}}},
		Clause:    operationinventory.Clause{Family: "family"}, OwnerQuestion: "U06",
	}}
	for _, row := range [][3]string{{"other", "family", "U06"}, {"sample", "other", "U06"}, {"sample", "family", "U07"}} {
		got.failure = ""
		if site := cliBinding(&got, joined, row[0], row[1], row[2]); got.failure == "" || site != (operationinventory.Site{}) {
			t.Errorf("binding helper accepted mismatched %q at %v", row, site)
		}
	}
	_, typed := operationinventory.Join(operationinventory.CLI, []operationinventory.Operation{joined[0].Operation}, operationinventory.Policy{}, "sample.classes", nil)
	for _, err := range []error{errors.New(typed.Error()), typed} {
		for _, row := range [][2]string{{"other kind", typed.Error()}, {"unclassified", "other text"}} {
			got.failure = ""
			cliFailure(&got, "diagnostic", row[0], row[1], err)
			if got.failure == "" {
				t.Errorf("diagnostic helper accepted %q from %T", row, err)
			}
		}
	}
}
