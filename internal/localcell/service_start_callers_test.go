package localcell

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

const serviceStartPackage = "github.com/witwave-ai/witself/internal/localcell"

var serviceStartNames = []string{
	"SupervisorPolicy", "RunAdmitted",
	"acquireServiceLease", "acquireServiceLeaseWithBoot", "acquireServiceLeaseForPlatform",
}

// serviceStartCallers is the closed list of the places that run a cell's host
// or take its lifetime lease. A new installed caller brings its own recovery of
// an open update, or it does not come in.
//
// A direct start cannot recover by itself, because this package may not import
// trust, which the recovery needs. The recovery also asks for the host lock as
// a *lockfile.Guard, and a direct start holds an *operationLock.
var serviceStartCallers = map[string]int{
	"internal/localcell/service_supervisor.go:SupervisorPolicy:SupervisorPolicy":       1,
	"internal/localcell/service_supervisor.go:(*Cell).Run:SupervisorPolicy":            1,
	"internal/localcell/service_supervisor.go:(*Cell).Run:acquireServiceLease":         1,
	"internal/localcell/service_supervisor.go:(*Cell).Run:acquireServiceLeaseWithBoot": 1,
	"internal/localcell/service_supervisor.go:newSupervisor:SupervisorPolicy":          1,

	"internal/localcell/service_foreground.go:(*Cell).acquireServiceLease:acquireServiceLease":                       1,
	"internal/localcell/service_foreground.go:(*Cell).acquireServiceLease:acquireServiceLeaseWithBoot":               1,
	"internal/localcell/service_foreground.go:(*Cell).acquireServiceLeaseWithBoot:acquireServiceLeaseWithBoot":       1,
	"internal/localcell/service_foreground.go:(*Cell).acquireServiceLeaseWithBoot:acquireServiceLeaseForPlatform":    1,
	"internal/localcell/service_foreground.go:(*Cell).acquireServiceLeaseForPlatform:acquireServiceLeaseForPlatform": 1,
	"internal/localcell/service_foreground.go:(*Cell).RunAdmitted:RunAdmitted":                                       1,
	"internal/localcell/service_foreground.go:(*Cell).RunAdmitted:SupervisorPolicy":                                  1,
	"internal/localcell/service_foreground.go:(*Cell).RunAdmitted:Run":                                               1,

	// The installed host program.
	"cmd/witself-service-host/launch_linux.go:launch:RunAdmitted": 1,

	// The development harness, which no release contains.
	"internal/tools/localcellharness/service.go:runServiceCommandForGOOS:SupervisorPolicy": 1,
	"internal/tools/localcellharness/service.go:runServiceCommandForGOOS:Run":              1,
	"internal/tools/localcellharness/task_host.go:runTaskHost:SupervisorPolicy":            1,
	"internal/tools/localcellharness/task_host.go:runTaskHost:Run":                         1,

	// The worker's registry and the server. Neither runs a cell.
	"cmd/witself-worker/main.go:runWorkerWithShutdown:Run": 1,
	"cmd/witself-server/main.go:serve:Run":                 1,
}

// serviceStartUses counts uses by "path:owner:name" in every non-test file,
// whatever system it is for. It counts each of serviceStartNames, and each
// selector .Run in this package's files and in the files that import it. The
// callee of a call without arguments is a command of os/exec: Cell.Run needs two.
func serviceStartUses(files fs.FS) (map[string]int, error) {
	uses, fset := map[string]int{}, token.NewFileSet()
	err := fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name != "." && (strings.HasPrefix(entry.Name(), ".") || slices.Contains([]string{"node_modules", "secrets", "vendor"}, entry.Name())) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		source, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(fset, name, source, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		runs := path.Dir(name) == "internal/localcell" || slices.ContainsFunc(file.Imports, func(spec *ast.ImportSpec) bool {
			imported, _ := strconv.Unquote(spec.Path.Value)
			return imported == serviceStartPackage
		})
		for _, declaration := range file.Decls {
			referencesDeclarations(declaration, func(owner string, node ast.Node) {
				commands := map[ast.Expr]bool{}
				ast.Inspect(node, func(node ast.Node) bool {
					switch node := node.(type) {
					case *ast.CallExpr:
						if len(node.Args) == 0 {
							commands[ast.Unparen(node.Fun)] = true
						}
					case *ast.SelectorExpr:
						if runs && node.Sel.Name == "Run" && !commands[node] {
							uses[name+":"+owner+":Run"]++
						}
					case *ast.Ident:
						if slices.Contains(serviceStartNames, node.Name) {
							uses[name+":"+owner+":"+node.Name]++
						}
					}
					return true
				})
			})
		}
		return nil
	})
	return uses, err
}

func serviceStartDifferences(found, listed map[string]int) []string {
	keys := maps.Clone(listed)
	maps.Copy(keys, found)
	var differences []string
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if found[key] != listed[key] {
			differences = append(differences, fmt.Sprintf("%s: found %d, listed %d", key, found[key], listed[key]))
		}
	}
	return differences
}

func TestServiceStartCallers(t *testing.T) {
	found, err := serviceStartUses(os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	for _, difference := range serviceStartDifferences(found, serviceStartCallers) {
		t.Error(difference)
	}
}

func TestServiceStartCallerRows(t *testing.T) {
	const (
		local  = "package localcell\n"
		policy = "package zz\n\nimport \"" + serviceStartPackage + "\"\n\nvar policy localcell.SupervisorPolicy\n"
	)
	type callerRow struct {
		name  string
		files map[string]string
		want  map[string]int
	}
	rows := []callerRow{
		{"policy", map[string]string{"internal/localcell/install/zz.go": policy},
			map[string]int{"internal/localcell/install/zz.go:policy:SupervisorPolicy": 1}},
		{"twice", map[string]string{"internal/localcell/zz.go": local + "func use(c *Cell) { c.RunAdmitted(); c.RunAdmitted() }\n"},
			map[string]int{"internal/localcell/zz.go:use:RunAdmitted": 2}},
		{"run_in_package", map[string]string{"internal/localcell/zz.go": local + "func use(c *Cell, p P) { c.Run(nil, p) }\n"},
			map[string]int{"internal/localcell/zz.go:use:Run": 1}},
		{"run_value", map[string]string{"cmd/zz/main.go": "package main\n\nimport cell \"" + serviceStartPackage + "\"\n\nfunc use(c *cell.Cell) { start(c.Run) }\n"},
			map[string]int{"cmd/zz/main.go:use:Run": 1}},
		{"command", map[string]string{"internal/localcell/zz.go": local + "func use(c *exec.Cmd) { _ = c.Run() }\n"}, nil},
		{"foreign", map[string]string{
			"internal/worker/zz.go":          "package worker\nfunc use(r *R) { r.Run(nil, 1) }\n",
			"internal/localcell/trust/zz.go": "package trust\nfunc use(r *R) { r.Run(nil, 1) }\n",
		}, nil},
		{"other_system", map[string]string{"internal/localcell/zz_plan9.go": "//go:build witselfreviewtwin\n\n" + local + "var policy SupervisorPolicy\n"},
			map[string]int{"internal/localcell/zz_plan9.go:policy:SupervisorPolicy": 1}},
		{"test_file", map[string]string{"internal/localcell/zz_test.go": local + "var policy SupervisorPolicy\n"}, nil},
		{"folders", map[string]string{".zz/zz.go": policy, "node_modules/zz.go": policy, "secrets/zz.go": policy, "vendor/zz.go": policy}, nil},
	}
	// Written out: a row made from serviceStartNames would go with its name.
	for _, name := range []string{"RunAdmitted", "acquireServiceLease", "acquireServiceLeaseWithBoot", "acquireServiceLeaseForPlatform"} {
		rows = append(rows, callerRow{name, map[string]string{"internal/localcell/zz.go": local + "func use(c *Cell) { c." + name + "() }\n"},
			map[string]int{"internal/localcell/zz.go:use:" + name: 1}})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			files := fstest.MapFS{}
			for name, source := range row.files {
				files[name] = &fstest.MapFile{Data: []byte(source)}
			}
			found, err := serviceStartUses(files)
			if err != nil || !maps.Equal(found, row.want) {
				t.Fatalf("found %v, %v, want %v", found, err, row.want)
			}
		})
	}
	const key = "cmd/zz/main.go:use:Run"
	for _, row := range []struct {
		name          string
		found, listed map[string]int
		want          string
	}{
		{"unlisted", map[string]int{key: 1}, map[string]int{}, key + ": found 1, listed 0"},
		{"gone", map[string]int{}, map[string]int{key: 1}, key + ": found 0, listed 1"},
		{"count", map[string]int{key: 2}, map[string]int{key: 1}, key + ": found 2, listed 1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := serviceStartDifferences(row.found, row.listed); !slices.Equal(got, []string{row.want}) {
				t.Fatalf("differences %q, want %q", got, row.want)
			}
		})
	}
}
