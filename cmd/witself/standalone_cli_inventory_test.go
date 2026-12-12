package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/operationinventory"
)

func TestStandaloneCLIOperations(t *testing.T) {
	const root = "../.."
	const mainFile = "cmd/witself/main.go"
	const routeFile = "cmd/witself/account_route.go"
	const checkpointFile = "cmd/witself/local_checkpoint_command.go"
	const assignments = "internal/operationinventory/testdata/cli.classes"
	const version = `case "version", "--version", "-v":`
	const export = "\tcase \"export\":\n\t\treturn exportCmd(args[1:])\n"
	const routeSet = `args[0] != "set"`
	const checkpointCreate = `op == "create"`
	const accountFamily = "Account console/access/inventory"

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
	edit := func(t *testing.T, file, old, replacement string) ([]operationinventory.Classification, int, error) {
		t.Helper()
		source, err := read(file)
		if err != nil {
			t.Fatal(err)
		}
		line := cliSourceLine(t, string(source), old)
		text := strings.ReplaceAll(string(source), "\r\n", "\n")
		edited := []byte(strings.Replace(text, old, replacement, 1))
		joined, err := result(func(path string) ([]byte, error) {
			if path == file {
				return edited, nil
			}
			return read(path)
		})
		return joined, line, err
	}
	healthy := func(t *testing.T) []operationinventory.Classification {
		t.Helper()
		joined, err := result(read)
		if err != nil || len(joined) == 0 {
			t.Fatalf("healthy CLI inventory: %v", err)
		}
		for _, item := range joined {
			if item.Clause.Family == "" && item.OwnerQuestion == "" {
				t.Fatalf("%s has no policy binding", item.Key)
			}
		}
		return joined
	}
	t.Run("healthy", func(t *testing.T) { healthy(t) })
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

func cliSourceLine(t *testing.T, source, text string) int {
	t.Helper()
	before, after, found := strings.Cut(strings.ReplaceAll(source, "\r\n", "\n"), text)
	if !found || strings.Contains(after, text) {
		t.Fatal("source edit must match exactly once")
	}
	return strings.Count(before, "\n") + 1
}

func cliBinding(t *testing.T, joined []operationinventory.Classification, key, family, question string) operationinventory.Site {
	t.Helper()
	for _, item := range joined {
		if item.Key == key && item.Clause.Family == family && item.OwnerQuestion == question {
			return item.Sites[0]
		}
	}
	t.Fatalf("%q did not bind family %q and question %q", key, family, question)
	return operationinventory.Site{}
}

func cliFailure(t *testing.T, assertion, kind, want string, err error) {
	t.Helper()
	var typed *operationinventory.Error
	if !errors.As(err, &typed) || typed.Kind != kind || typed.Error() != want {
		t.Fatalf("%s: want %s %q, got %v", assertion, kind, want, err)
	}
}
