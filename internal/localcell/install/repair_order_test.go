package install

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const repairOrderFile = "repair_linux_amd64.go"

func repairOrderParse(t *testing.T, name string, source any) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("could not parse a source file (%T)", err)
	}
	return file
}

// repairOrderName spells an identifier or a chain of selectors.
func repairOrderName(node ast.Expr) string {
	switch node := node.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.SelectorExpr:
		return repairOrderName(node.X) + "." + node.Sel.Name
	}
	return ""
}

// repairOrderSteps are the calls on the republication and fault repair path.
var repairOrderSteps = map[string]string{
	"trust.HoldInstallation":    "the record hold",
	"holdRepairEntryPair":       "the operation hold",
	"cell.OrdinaryWriterAdvice": "the writer question",
	"check":                     "the outer admission",
	"beforeSession":             "the seam before the session",
	"cell.MaintenanceAdvice":    "the maintenance read",
	"trust.Republish":           "the republication",
	"ctx.Err":                   "the look at the context",
	"cell.RepairFault":          "the fault repair",
}

// repairOrder lists the steps of Repair in the order in which they stand. It
// follows the functions of the same file and gives their looks at a name with
// what the call hands them, so a look cannot hide in a helper, nor can a step.
func repairOrder(file *ast.File) []string {
	functions := map[string]*ast.FuncDecl{}
	for _, declaration := range file.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
			functions[fn.Name.Name] = fn
		}
	}
	var order []string
	var follow func(*ast.FuncDecl, map[string]string)
	follow = func(fn *ast.FuncDecl, known map[string]string) {
		value := func(argument ast.Expr) string {
			if literal, ok := argument.(*ast.BasicLit); ok && literal.Kind == token.STRING {
				text, _ := strconv.Unquote(literal.Value)
				return text
			}
			name := repairOrderName(argument)
			if text, ok := known[name]; ok {
				return text
			}
			return "<" + name + ">"
		}
		visit := func(call *ast.CallExpr) {
			name := repairOrderName(call.Fun)
			switch callee := functions[name]; {
			case name == "ctx.Err" && fn.Name.Name == "republishRepairEntry":
			case repairOrderSteps[name] != "" && (fn.Name.Name == "Repair" || fn.Name.Name == "repair"):
				order = append(order, repairOrderSteps[name])
			case repairOrderSteps[name] != "":
				order = append(order, repairOrderSteps[name]+" in "+fn.Name.Name)
			case name == "removeHasDescriptor":
				order = append(order, "the look at the service record")
			case name == "os.Lstat":
				look := "a look at an unknown name"
				if join, ok := call.Args[0].(*ast.CallExpr); ok && repairOrderName(join.Fun) == "filepath.Join" {
					var parts []string
					for _, argument := range join.Args {
						parts = append(parts, value(argument))
					}
					look = "the look at " + strings.Join(parts, "/")
				}
				order = append(order, look)
			case callee != nil && callee != fn:
				handed, i := map[string]string{}, 0
				for _, field := range callee.Type.Params.List {
					for _, parameter := range field.Names {
						handed[parameter.Name] = value(call.Args[i])
						i++
					}
				}
				follow(callee, handed)
			}
		}
		// A call comes after the calls in its own arguments.
		var open []ast.Node
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if node != nil {
				open = append(open, node)
				return true
			}
			if call, ok := open[len(open)-1].(*ast.CallExpr); ok {
				visit(call)
			}
			open = open[:len(open)-1]
			return true
		})
	}
	if repair := functions["Repair"]; repair != nil {
		follow(repair, map[string]string{"root": "root"})
	}
	return order
}

// The advisory reads precede the held admission and the writer session.
// The held phase ends before fault repair.
func TestRepairEntryOrder(t *testing.T) {
	want := []string{
		"the maintenance read", "the look at root/manifest.json", "the look at root/pg/PG_VERSION",
		"the record hold in republishRepairEntry", "the operation hold in republishRepairEntry",
		"the writer question in republishRepairEntry", "the outer admission in republishRepairEntry",
		"the seam before the session in republishRepairEntry", "the look at root/manifest.json", "the look at root/pg/PG_VERSION",
		"the republication in republishRepairEntry",
		"the look at the service record", "the look at the context", "the fault repair",
	}
	if got := repairOrder(repairOrderParse(t, repairOrderFile, nil)); !slices.Equal(got, want) {
		t.Fatalf("Repair makes %q, want %q", got, want)
	}

	const (
		advice  = "cell.MaintenanceAdvice()\n"
		looks   = "looks(root)\n"
		publish = "republishRepairEntry(ctx, root)\n"
		record  = "removeHasDescriptor(root)\n"
		context = "outcome(ctx.Err() != nil)\n"
		fault   = "cell.RepairFault(ctx)\n"
		seam    = "\tbeforeSession()\n"
		recheck = "\tlooks(root)\n"
		helpers = `
func looks(root string) bool { return look(root, "manifest.json") && look(root, "pg/PG_VERSION") }
func look(root, name string) bool { _, err := os.Lstat(filepath.Join(root, name)); return err == nil }
func republishRepairEntry(ctx context.Context, root string) {
	trust.HoldInstallation(ctx, root)
	holdRepairEntryPair(ctx, root)
	check := func(ctx context.Context) error { return cell.OrdinaryWriterAdvice(ctx, revalidate) }
	check(ctx)
` + seam + recheck + `	trust.Republish(ctx, root, id, check)
}
`
	)
	repair := func(body, helpers string) []string {
		return repairOrder(repairOrderParse(t, "other.go", "package install\nfunc Repair(ctx context.Context, root string) {\n"+body+"}\n"+helpers))
	}
	if got := repair(advice+looks+publish+record+context+fault, helpers); !slices.Equal(got, want) {
		t.Fatalf("the check reads the right order as %q", got)
	}
	for name, got := range map[string][]string{
		"no maintenance read":       repair(looks+publish+record+context+fault, helpers),
		"no looks":                  repair(advice+publish+record+context+fault, helpers),
		"one look":                  repair(advice+looks+publish+record+context+fault, strings.Replace(helpers, ` && look(root, "pg/PG_VERSION")`, "", 1)),
		"looks swapped":             repair(advice+looks+publish+record+context+fault, strings.NewReplacer("manifest.json", "pg/PG_VERSION", "pg/PG_VERSION", "manifest.json").Replace(helpers)),
		"no republication":          repair(advice+looks+record+context+fault, helpers),
		"no look at the record":     repair(advice+looks+publish+context+fault, helpers),
		"no look at the context":    repair(advice+looks+publish+record+"outcome(false)\n"+fault, helpers),
		"no fault repair":           repair(advice+looks+publish+record+context, helpers),
		"republication first":       repair(publish+advice+looks+record+context+fault, helpers),
		"looks first":               repair(looks+advice+publish+record+context+fault, helpers),
		"looks after":               repair(advice+publish+looks+record+context+fault, helpers),
		"fault repair first":        repair(advice+looks+fault+publish+record+context, helpers),
		"context before":            repair(advice+looks+context+publish+record+fault, helpers),
		"two republications":        repair(advice+looks+publish+publish+record+context+fault, helpers),
		"republication in a helper": repair(advice+looks+"publish(ctx, root, id)\n"+record+context+fault, helpers+"func publish(ctx context.Context, root, id string) {\ntrust.Republish(ctx, root, id, check)\n}\n"),
		"no record hold":            repair(advice+looks+publish+record+context+fault, strings.Replace(helpers, "trust.HoldInstallation(ctx, root)", "", 1)),
		"no operation hold":         repair(advice+looks+publish+record+context+fault, strings.Replace(helpers, "holdRepairEntryPair(ctx, root)", "", 1)),
		"no writer question":        repair(advice+looks+publish+record+context+fault, strings.Replace(helpers, "cell.OrdinaryWriterAdvice(ctx, revalidate)", "nil", 1)),
		"no outer admission":        repair(advice+looks+publish+record+context+fault, strings.Replace(helpers, "\n\tcheck(ctx)", "", 1)),
		"no held looks":             repair(advice+looks+publish+record+context+fault, strings.Replace(helpers, recheck, "", 1)),
		"held looks before seam":    repair(advice+looks+publish+record+context+fault, strings.Replace(helpers, seam+recheck, recheck+seam, 1)),
		"held looks before check":   repair(advice+looks+publish+record+context+fault, strings.Replace(helpers, "\tcheck(ctx)\n"+seam+recheck, recheck+"\tcheck(ctx)\n"+seam, 1)),
		"operation before record":   repair(advice+looks+publish+record+context+fault, strings.NewReplacer("trust.HoldInstallation(ctx, root)", "holdRepairEntryPair(ctx, root)", "holdRepairEntryPair(ctx, root)", "trust.HoldInstallation(ctx, root)").Replace(helpers)),
	} {
		if slices.Equal(got, want) {
			t.Errorf("the check accepts a repair with %s", name)
		}
	}
}

// repairOrderCallers names every declaration of a file that mentions a function
// of the trust package, so a function value or another import name cannot hide
// one.
func repairOrderCallers(file *ast.File, function string) []string {
	var callers []string
	for _, declaration := range file.Decls {
		where := "package level"
		if fn, ok := declaration.(*ast.FuncDecl); ok {
			where = fn.Name.Name
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			if name, ok := node.(*ast.Ident); ok && name.Name == function {
				callers = append(callers, where)
			}
			return true
		})
	}
	return callers
}

// repairOrderRepository gives the callers by file. The walk reads every non-test
// Go file outside the trust package, whatever its build constraint is. A dot
// directory can hold another checkout.
func repairOrderRepository(t *testing.T, function string) map[string][]string {
	t.Helper()
	root := filepath.Join("..", "..", "..")
	got := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || path == filepath.Join(root, "internal", "localcell", "trust")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(source, []byte(function)) {
			return err
		}
		name, err := filepath.Rel(root, path)
		if callers := repairOrderCallers(repairOrderParse(t, path, source), function); callers != nil {
			got[filepath.ToSlash(name)] = callers
		}
		return err
	})
	if err != nil {
		t.Fatalf("could not read the repository's sources: %v", err)
	}
	return got
}

// The repair is the one carrier of the republication. A second caller is added
// here on purpose, with its own answer to the maintenance fence.
func TestRepairEntryCallers(t *testing.T) {
	want := map[string][]string{"internal/localcell/install/" + repairOrderFile: {"republishRepairEntry"}}
	if got := repairOrderRepository(t, "Republish"); !reflect.DeepEqual(got, want) {
		t.Fatalf("callers of the republication: %v, want %v", got, want)
	}
	for name, body := range map[string]string{
		"second call":    "func republishRepairEntry() { trust.Republish(ctx, root, id, check); trust.Republish(ctx, root, id, check) }",
		"second caller":  "func republishRepairEntry() { trust.Republish(ctx, root, id, check) }\nfunc Start() { trust.Republish(ctx, root, id, check) }",
		"function value": "func republishRepairEntry() { trust.Republish(ctx, root, id, check) }\nvar republish = trust.Republish",
		"other import":   "func republishRepairEntry() { trust.Republish(ctx, root, id, check) }\nfunc Start() { other.Republish(ctx, root, id, check) }",
	} {
		if callers := repairOrderCallers(repairOrderParse(t, "other.go", "package install\n"+body), "Republish"); slices.Equal(callers, want["internal/localcell/install/"+repairOrderFile]) {
			t.Errorf("the check misses a %s", name)
		}
	}
}

// Three places ask the journal for the activated generation. A fourth is added
// here on purpose, with its own answer to an outdated journal and to a fence
// that another process holds.
func TestActivatedGenerationCallers(t *testing.T) {
	const function, launch = "ReadActivatedGeneration", "internal/localcell/install/service_linux_amd64.go"
	want := map[string][]string{
		"internal/localcell/hostentry/start_linux.go": {"Prepare"},
		"internal/localcell/install/remove_linux.go":  {"removeStopInstall"},
		launch: {"prepareLaunch"},
	}
	if got := repairOrderRepository(t, function); !reflect.DeepEqual(got, want) {
		t.Fatalf("L2 callers of the activated generation's name: %v, want %v", got, want)
	}
	const call = "func prepareLaunch() { trust.ReadActivatedGeneration(ctx, root) }"
	for name, body := range map[string]string{
		"second call":    "func prepareLaunch() { trust.ReadActivatedGeneration(ctx, root); trust.ReadActivatedGeneration(ctx, root) }",
		"second caller":  call + "\nfunc repeat() { trust.ReadActivatedGeneration(ctx, root) }",
		"function value": call + "\nvar activated = trust.ReadActivatedGeneration",
		"other import":   call + "\nfunc repeat() { other.ReadActivatedGeneration(ctx, root) }",
		"removed call":   "func prepareLaunch() {}",
	} {
		if callers := repairOrderCallers(repairOrderParse(t, "other.go", "package install\n"+body), function); slices.Equal(callers, want[launch]) {
			t.Errorf("L2 the check misses a %s", name)
		}
	}
}

func serviceBindingCallers(file *ast.File) []string {
	return slices.DeleteFunc(repairOrderCallers(file, "readServiceBinding"), func(name string) bool {
		return name == "readServiceBinding"
	})
}

func usesBindingAsLaunchArgument(file *ast.File) bool {
	for _, declaration := range file.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "prepareLaunch" || fn.Body == nil {
			continue
		}
		records := map[string]bool{}
		var calls []*ast.CallExpr
		noteBinding := func(name ast.Expr, values []ast.Expr) {
			if len(values) == 1 {
				if call, ok := ast.Unparen(values[0]).(*ast.CallExpr); ok && repairOrderName(call.Fun) == "readServiceBinding" {
					records[repairOrderName(name)] = true
				}
			}
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.AssignStmt:
				if len(node.Lhs) > 0 {
					noteBinding(node.Lhs[0], node.Rhs)
				}
			case *ast.ValueSpec:
				noteBinding(node.Names[0], node.Values)
			case *ast.CallExpr:
				calls = append(calls, node)
			}
			return true
		})
		for _, call := range calls {
			for _, arg := range call.Args {
				usesRecord := false
				ast.Inspect(arg, func(node ast.Node) bool {
					if field, ok := node.(*ast.SelectorExpr); ok && records[repairOrderName(ast.Unparen(field.X))] {
						usesRecord = true
					}
					return !usesRecord
				})
				if usesRecord {
					return true
				}
			}
		}
	}
	return false
}

func TestServiceBindingCallers(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var callers []string
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file := repairOrderParse(t, name, nil)
		callers = append(callers, serviceBindingCallers(file)...)
		if usesBindingAsLaunchArgument(file) {
			t.Fatal("launch passed a member of the binding as a call argument")
		}
	}
	slices.Sort(callers)
	want := []string{"chooseStopGeneration", "prepareLaunch", "readServiceSelection", "repairBinaries", "repeat"}
	if !slices.Equal(callers, want) {
		t.Fatalf("binding readers %q, want %q", callers, want)
	}
	const fixture = `package install
func chooseStopGeneration() { readServiceBinding() }
func prepareLaunch() { record, _, _ := readServiceBinding(); hostentry.Open(ctx, root, generation, host) }
func readServiceSelection() { readServiceBinding() }
func repairBinaries() { readServiceBinding() }
func repeat() { readServiceBinding() }
`
	extra := serviceBindingCallers(repairOrderParse(t, "extra.go", fixture+"func unexpected() { readServiceBinding() }\n"))
	if slices.Equal(extra, want) {
		t.Fatal("binding inventory accepted an additional reader")
	}
	bad := strings.Replace(fixture, "root, generation, host", "root, record.Generation, host", 1)
	if usesBindingAsLaunchArgument(repairOrderParse(t, "good.go", fixture)) ||
		!usesBindingAsLaunchArgument(repairOrderParse(t, "bad.go", bad)) {
		t.Fatal("argument check did not distinguish the journal from the binding")
	}
	for _, row := range []struct{ name, declaration, argument string }{
		{"var", "var binding = readServiceBinding(root)", "binding.Generation"},
		{"multi_var", "var binding, kind, err = readServiceBinding(root)", "binding.Generation"},
		{"parenthesized", "binding, _, _ := readServiceBinding(root)", "(binding).Generation"},
	} {
		t.Run("S2/"+row.name, func(t *testing.T) {
			source := "package install\nfunc (*serviceLaunch) prepareLaunch() { " + row.declaration +
				"; hostentry.Open(ctx, root, " + row.argument + ", host) }"
			if !usesBindingAsLaunchArgument(repairOrderParse(t, "bad.go", source)) {
				t.Fatalf("argument check missed %s from %s", row.argument, row.declaration)
			}
		})
	}
}

func TestServiceSelectionReaders(t *testing.T) {
	for name, want := range map[string]map[string][]string{
		"ReadActivationPairs":        {"internal/localcell/install/remove_linux.go": {"chooseStopGeneration"}},
		"ReadRegistrationActivation": {"internal/localcell/install/service_linux_amd64.go": {"serviceDefaults"}},
		"readServiceSelection":       {"internal/localcell/install/binding_linux.go": {"readServiceSelection"}, "internal/localcell/install/service_linux_amd64.go": {"observe", "observe"}},
	} {
		if got := repairOrderRepository(t, name); !reflect.DeepEqual(got, want) {
			t.Errorf("callers of %s: %v, want %v", name, got, want)
		}
	}
}

// launchOrder lists where the launch first mentions each of its steps, every
// question for the activated generation, the foreground exec arguments, and
// what each call of confirm is told to expect.
func launchOrder(file *ast.File) []string {
	const question = "trust.ReadActivatedGeneration"
	steps := map[string][]string{
		"prepareLaunch": {"s.prepare", question, "lockfile.AcquireExisting", "s.descriptor", "hostentry.Open", "readServiceBinding", "bindingMatches", "s.cell.SetServiceDesiredState"},
		"launchFresh":   {"host.Pair", "host.Close", "s.adapter.Apply", "handoff.Close"},
		"repeat":        {"readServiceBinding"},
	}
	var order []string
	for _, declaration := range file.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		seen := map[string]bool{}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				name := repairOrderName(node.Fun)
				if _, plain := node.Fun.(*ast.Ident); plain && slices.Contains(steps[fn.Name.Name], name) && !seen[name] {
					seen[name] = true
					order = append(order, fn.Name.Name+" "+name)
				}
				if name == "s.confirm" && len(node.Args) != 0 {
					arg := ast.Unparen(node.Args[len(node.Args)-1])
					expected := repairOrderName(arg)
					if address, ok := arg.(*ast.UnaryExpr); ok && address.Op == token.AND {
						expected = "&" + repairOrderName(ast.Unparen(address.X))
					}
					order = append(order, fn.Name.Name+" confirms "+expected)
				}
				if name == "s.replace" {
					args := make([]string, 0, len(node.Args))
					for _, arg := range node.Args {
						args = append(args, repairOrderName(arg))
					}
					order = append(order, fn.Name.Name+" replaces with "+strings.Join(args, ", "))
				}
			case *ast.SelectorExpr:
				if name := repairOrderName(node); slices.Contains(steps[fn.Name.Name], name) && (!seen[name] || name == question) {
					seen[name] = true
					order = append(order, fn.Name.Name+" "+name)
				}
			}
			return true
		})
	}
	return order
}

// Behind .handoff.lock the question for the activated generation would find the
// launch itself in its way. Before the preparation its answer could be older
// than the descriptor. Fresh registration keeps the locked activation pair
// and repeat learns the pair at live confirmation.
func TestServiceLaunchOrder(t *testing.T) {
	want := []string{
		"prepareLaunch s.prepare", "prepareLaunch trust.ReadActivatedGeneration", "prepareLaunch lockfile.AcquireExisting",
		"prepareLaunch s.descriptor", "prepareLaunch hostentry.Open", "prepareLaunch readServiceBinding", "prepareLaunch bindingMatches", "prepareLaunch s.cell.SetServiceDesiredState",
		"launchFresh replaces with ctx, fresh.Payload.Host, fresh.InstallationID",
		"launchFresh host.Pair", "launchFresh host.Close", "launchFresh s.adapter.Apply", "launchFresh handoff.Close", "launchFresh confirms &selection",
		"repeat readServiceBinding", "repeat confirms nil",
	}
	if got := launchOrder(repairOrderParse(t, "service_linux_amd64.go", nil)); !slices.Equal(got, want) {
		t.Fatalf("L1 the launch makes %q, want %q", got, want)
	}

	const (
		prepare  = "s.prepare()\n"
		question = "name := trust.ReadActivatedGeneration()\n"
		lock     = "lockfile.AcquireExisting()\n"
		open     = "s.descriptor()\nhostentry.Open()\n"
		binding  = "readServiceBinding()\nbindingMatches(binding, host.Pair, host.Predecessor)\n"
		state    = "s.cell.SetServiceDesiredState()\n"
		rest     = open + binding + state
		replace  = "s.replace(ctx, fresh.Payload.Host, fresh.InstallationID)\n"
		keep     = "selection := host.Pair\n"
		release  = "host.Close()\ns.adapter.Apply()\nhandoff.Close()\n"
		confirm  = "s.confirm(ctx, d, &selection)\n"
		again    = "readServiceBinding()\ns.confirm(ctx, d, nil)\n"
		fresh    = replace + keep + release + confirm
	)
	launch := func(first, second, third string) []string {
		return launchOrder(repairOrderParse(t, "other.go", "package install\nfunc (s *serviceLaunch) prepareLaunch() {\n"+first+
			"}\nfunc (s *serviceLaunch) launchFresh() {\n"+second+"}\nfunc (s *serviceLaunch) repeat() {\n"+third+"}\n"))
	}
	if got := launch(prepare+question+lock+rest, fresh, again); !slices.Equal(got, want) {
		t.Fatalf("L1 the check reads the right order as %q", got)
	}
	for name, got := range map[string][]string{
		"the question behind the lock":       launch(prepare+lock+question+rest, fresh, again),
		"the question before the first step": launch(question+prepare+lock+rest, fresh, again),
		"a second question":                  launch(prepare+question+lock+question+rest, fresh, again),
		"no question":                        launch(prepare+lock+rest, fresh, again),
		"binding read after requested state": launch(prepare+question+lock+open+state+binding, fresh, again),
		"the generation kept too late":       launch(prepare+question+lock+rest, replace+release+keep+confirm, again),
		"another generation after Apply":     launch(prepare+question+lock+rest, replace+keep+release+again, again),
		"another generation in repeat":       launch(prepare+question+lock+rest, fresh, confirm),
		"placeholder in repeat":              launch(prepare+question+lock+rest, fresh, "s.confirm(ctx, d, d.Payload.Generation)"),
		"the early repeat read omitted":      launch(prepare+question+lock+rest, fresh, "s.confirm(ctx, d, nil)"),
		"installation ID from the result":    launch(prepare+question+lock+rest, "s.replace(ctx, fresh.Payload.Host, s.result.InstallationID)\n"+keep+release+confirm, again),
	} {
		if slices.Equal(got, want) {
			t.Errorf("L1 the check accepts a launch with %s", name)
		}
	}
}

// What the step before the fault repair makes of the republication's answer.
// The rows after a possible write have no seam at the command itself.
func TestRepairEntryOutcome(t *testing.T) {
	const leaf = ".witself-service-host.next"
	written := trust.RepublishResult{Written: true, MayHaveWritten: true}
	marked := trust.RepublishResult{MayHaveWritten: true}
	cause := func(cause RepairEntryCause) RepairEntry { return RepairEntry{Cause: cause} }
	for _, row := range []struct {
		name      string
		tried     bool
		cause     RepairEntryCause
		got       trust.RepublishResult
		err       error
		entry     RepairEntry
		ended     RepairReason
		cancelled RepairEntry // the same for a cancelled command
		stopped   RepairReason
	}{
		{name: "right", tried: true, got: trust.RepublishResult{Right: true}, entry: RepairEntry{State: RepairEntryRight}, cancelled: RepairEntry{State: RepairEntryRight}},
		{name: "written", tried: true, got: written, entry: RepairEntry{State: RepairEntryWritten}, cancelled: RepairEntry{State: RepairEntryWritten}, stopped: RepairNotStopped},

		// An error after a possible write ends the repair, whatever its reason is.
		{name: "write_state_io", tried: true, got: marked, err: trust.ReasonStateIO, ended: RepairWriteFailed, stopped: RepairNotStopped},
		{name: "write_entry_invalid", tried: true, got: marked, err: trust.ReasonEntryInvalid, ended: RepairWriteFailed, stopped: RepairNotStopped},
		{name: "write_installation_invalid", tried: true, got: marked, err: trust.ReasonInstallationInvalid, ended: RepairWriteFailed, stopped: RepairNotStopped},

		// Refusals before a write.
		{name: "leaf", tried: true, got: trust.RepublishResult{Leaf: leaf}, err: trust.ReasonEntryInvalid,
			entry: RepairEntry{Cause: RepairCauseBlocked, Leaf: leaf}, cancelled: RepairEntry{Cause: RepairCauseBlocked, Leaf: leaf}},
		{name: "entry_invalid", tried: true, err: trust.ReasonEntryInvalid, entry: cause(RepairCauseUnreadable), cancelled: RepairEntry{Cancelled: true}},
		{name: "installation_busy", tried: true, err: trust.ReasonInstallationBusy, entry: cause(RepairCauseBusy), cancelled: RepairEntry{Cancelled: true}},
		{name: "owned_update", tried: true, err: localcell.ErrUpdateOpen, entry: cause(RepairCauseMaintenance), cancelled: RepairEntry{Cancelled: true}},
		{name: "handoff_transition_invalid", tried: true, err: trust.ReasonHandoffTransition, entry: cause(RepairCauseNothing), cancelled: RepairEntry{Cancelled: true}},
		{name: "installation_outdated", tried: true, err: trust.ReasonInstallationOutdated, entry: cause(RepairCauseReinstall), cancelled: RepairEntry{Cancelled: true}},
		{name: "installation_regressed", tried: true, err: trust.ReasonInstallationRegressed, entry: cause(RepairCauseReinstall), cancelled: RepairEntry{Cancelled: true}},
		{name: "installation_invalid", tried: true, err: trust.ReasonInstallationInvalid, entry: cause(RepairCauseUnreadable), cancelled: RepairEntry{Cancelled: true}},
		{name: "state_io", tried: true, err: trust.ReasonStateIO, entry: cause(RepairCauseUnreadable), cancelled: RepairEntry{Cancelled: true}},
		{name: "state_invalid", tried: true, err: trust.ReasonStateInvalid, entry: cause(RepairCauseUnreadable), cancelled: RepairEntry{Cancelled: true}},
		{name: "generation_invalid", tried: true, err: trust.ReasonGenerationInvalid, entry: cause(RepairCauseUnreadable), cancelled: RepairEntry{Cancelled: true}},
		{name: "wrong_platform", tried: true, err: trust.ReasonWrongPlatform, entry: cause(RepairCauseUnreadable), cancelled: RepairEntry{Cancelled: true}},
		{name: "unnamed", tried: true, err: errors.New("other"), entry: cause(RepairCauseUnreadable), cancelled: RepairEntry{Cancelled: true}},

		// The republication was not tried.
		{name: "maintenance", cause: RepairCauseMaintenance, entry: cause(RepairCauseMaintenance), cancelled: RepairEntry{Cancelled: true}},
		{name: "unreadable", cause: RepairCauseUnreadable, entry: cause(RepairCauseUnreadable), cancelled: RepairEntry{Cancelled: true}},
		{name: "incomplete", cause: RepairCauseIncomplete, entry: cause(RepairCauseIncomplete), cancelled: RepairEntry{Cancelled: true}},
		{name: "no_manifest"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if entry, ended := repairEntryOutcome(row.tried, row.cause, row.got, row.err, false); entry != row.entry || ended != row.ended {
				t.Fatalf("the outcome is %+v and %q, want %+v and %q", entry, ended, row.entry, row.ended)
			}
			if entry, ended := repairEntryOutcome(row.tried, row.cause, row.got, row.err, true); entry != row.cancelled || ended != row.stopped {
				t.Fatalf("the outcome of a cancelled command is %+v and %q, want %+v and %q", entry, ended, row.cancelled, row.stopped)
			}
		})
	}
}

// The same with what the republication says of the record service/binding.json.
func TestRepairBindingOutcome(t *testing.T) {
	const leaf = "binding.json"
	right := trust.RepublishResult{Right: true}
	written := trust.RepublishResult{Written: true, MayHaveWritten: true}
	marked := trust.RepublishResult{MayHaveWritten: true}
	with := func(got trust.RepublishResult, changes ...func(*trust.RepublishResult)) trust.RepublishResult {
		for _, change := range changes {
			change(&got)
		}
		return got
	}
	due := func(got *trust.RepublishResult) { got.BindingDue = true }
	begun := func(got *trust.RepublishResult) { got.BindingDue, got.BindingMayHaveWritten = true, true }
	bound := func(got *trust.RepublishResult) { begun(got); got.BindingWritten = true }
	refused := func(got *trust.RepublishResult) { got.BindingRefused = true }
	foreign := func(got *trust.RepublishResult) { got.Leaf = leaf }
	entry := func(state RepairEntryState, binding RepairBindingState, alone bool) RepairEntry {
		return RepairEntry{State: state, Binding: binding, Alone: alone}
	}
	const unsaid, unknown = RepairBindingUnsaid, RepairEntryNotChecked
	blocked := RepairEntry{Cause: RepairCauseBlocked, Leaf: leaf}
	blockedLate := RepairEntry{Cause: RepairCauseBlocked, Leaf: leaf, Binding: RepairBindingRefused}
	rightOnly, given := RepairEntry{State: RepairEntryRight}, RepairEntry{Cancelled: true}
	rightUnread := RepairEntry{State: RepairEntryRight, Cause: RepairCauseUnreadable, Binding: RepairBindingRefused}
	for _, row := range []struct {
		name      string
		got       trust.RepublishResult
		err       error
		entry     RepairEntry
		ended     RepairReason
		cancelled RepairEntry // the same for a cancelled command
		stopped   RepairReason
	}{
		{"O2/binding_alone", with(right, bound), nil, entry(RepairEntryWritten, RepairBindingWritten, true), "",
			entry(RepairEntryWritten, RepairBindingWritten, true), RepairNotStopped},
		{"O2/both", with(written, bound), nil, entry(RepairEntryWritten, RepairBindingWritten, false), "",
			entry(RepairEntryWritten, RepairBindingWritten, false), RepairNotStopped},
		{"O2/right", trust.RepublishResult{Right: true, BindingRight: true}, nil, rightOnly, "", rightOnly, ""},

		// After a written entry. No answer names the leaf.
		{"O3/foreign", with(written, foreign, refused), trust.ReasonServiceBindingInvalid, entry(RepairEntryWritten, RepairBindingRefused, false), RepairWriteFailed,
			entry(RepairEntryWritten, unsaid, false), RepairNotStopped},
		{"O3/failed_read", with(written, refused), trust.ReasonStateIO, entry(RepairEntryWritten, RepairBindingRefused, false), RepairWriteFailed,
			entry(RepairEntryWritten, unsaid, false), RepairNotStopped},
		{"O3/refused_write", with(written, due, refused), trust.ReasonStateIO, entry(RepairEntryWritten, RepairBindingRefused, false), RepairWriteFailed,
			entry(RepairEntryWritten, unsaid, false), RepairNotStopped},
		{"O3/failed_write", with(written, begun, refused), trust.ReasonServiceBindingWrite, entry(RepairEntryWritten, RepairBindingUnsure, false), RepairWriteFailed,
			entry(RepairEntryWritten, RepairBindingUnsure, false), RepairNotStopped},

		// After a right entry.
		{"O4/foreign", with(right, foreign, refused), trust.ReasonServiceBindingInvalid, blockedLate, "", blocked, ""},
		{"O4/failed_read", with(right, refused), trust.ReasonStateIO, rightUnread, "", rightOnly, ""},
		{"O4/refused_write", with(right, due, refused), trust.ReasonStateIO, rightUnread, "", RepairEntry{State: RepairEntryRight, Cancelled: true}, ""},
		{"O4/update_open", with(right, due, refused), localcell.ErrUpdateOpen,
			RepairEntry{State: RepairEntryRight, Cause: RepairCauseMaintenance, Binding: RepairBindingRefused}, "", RepairEntry{State: RepairEntryRight, Cancelled: true}, ""},
		{"O4/failed_write", with(right, begun, refused), trust.ReasonServiceBindingWrite, entry(unknown, RepairBindingUnsure, true), RepairWriteFailed,
			entry(unknown, RepairBindingUnsure, true), RepairNotStopped},

		// The session refused, or its closing check failed: only the marks stand.
		{"O5/entry", marked, trust.ReasonInstallationInvalid, entry(unknown, unsaid, false), RepairWriteFailed, entry(unknown, unsaid, false), RepairNotStopped},
		{"O5/entry_due", with(marked, due), trust.ReasonInstallationInvalid, entry(unknown, unsaid, false), RepairWriteFailed, entry(unknown, unsaid, false), RepairNotStopped},
		{"O5/binding", with(trust.RepublishResult{}, begun), trust.ReasonInstallationInvalid, entry(unknown, RepairBindingUnsure, true), RepairWriteFailed,
			entry(unknown, RepairBindingUnsure, true), RepairNotStopped},
		{"O5/both", with(marked, begun), trust.ReasonInstallationInvalid, entry(unknown, RepairBindingUnsure, false), RepairWriteFailed,
			entry(unknown, RepairBindingUnsure, false), RepairNotStopped},
		{"O5/neither", with(trust.RepublishResult{}, due), trust.ReasonInstallationInvalid, RepairEntry{Cause: RepairCauseUnreadable}, "", given, ""},

		// The first look.
		{"O6/foreign", with(trust.RepublishResult{}, foreign), trust.ReasonServiceBindingInvalid, blocked, "", blocked, ""},
		{"O6/failed_read", with(trust.RepublishResult{}, refused), trust.ReasonStateIO,
			RepairEntry{Cause: RepairCauseUnreadable, Binding: RepairBindingRefused}, "", given, ""},
		{"O6/failed_read_right", with(right, refused), trust.ReasonStateIO, rightUnread, "", rightOnly, ""},
		{"O6/state_io", trust.RepublishResult{}, trust.ReasonStateIO, RepairEntry{Cause: RepairCauseUnreadable}, "", given, ""},
		{"O6/no_leaf", trust.RepublishResult{}, trust.ReasonServiceBindingInvalid, RepairEntry{Cause: RepairCauseUnreadable}, "", given, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if entry, ended := repairEntryOutcome(true, RepairCauseNone, row.got, row.err, false); entry != row.entry || ended != row.ended {
				t.Fatalf("the outcome is %+v and %q, want %+v and %q", entry, ended, row.entry, row.ended)
			}
			if entry, ended := repairEntryOutcome(true, RepairCauseNone, row.got, row.err, true); entry != row.cancelled || ended != row.stopped {
				t.Fatalf("the outcome of a cancelled command is %+v and %q, want %+v and %q", entry, ended, row.cancelled, row.stopped)
			}
		})
	}
	// Cancelled over a right entry. Only a record that was due is spoken of.
	t.Run("O4b", func(t *testing.T) {
		for _, row := range []struct {
			got  trust.RepublishResult
			want RepairEntry
		}{
			{with(right, due, refused), RepairEntry{State: RepairEntryRight, Cancelled: true}},
			{with(right, refused), rightOnly},
		} {
			if entry, ended := repairEntryOutcome(true, RepairCauseNone, row.got, trust.ReasonStateIO, true); entry != row.want || ended != "" {
				t.Errorf("the outcome of a cancelled command is %+v and %q, want %+v", entry, ended, row.want)
			}
		}
	})
}

// What becomes of the fault repair's answer beside the entry.
func TestRepairEntryReason(t *testing.T) {
	blocked, reinstall := RepairEntry{Cause: RepairCauseBlocked, Leaf: "witself-service-host"}, RepairEntry{Cause: RepairCauseReinstall}
	for _, row := range []struct {
		name    string
		answer  RepairResult
		entry   RepairEntry
		reason  RepairReason
		changed bool
	}{
		{"blocked", RepairResult{Reason: RepairNone}, blocked, RepairEntryBlocked, false},
		{"reinstall", RepairResult{Reason: RepairNone}, reinstall, RepairReinstallRequired, false},
		{"blocked_changed", RepairResult{Reason: RepairNone, MayHaveChanged: true}, blocked, RepairNone, true},
		{"reinstall_changed", RepairResult{Reason: RepairNone, MayHaveChanged: true}, reinstall, RepairNone, true},
		{"written", RepairResult{Reason: RepairNone}, RepairEntry{State: RepairEntryWritten}, RepairNone, true},
		{"written_refused", RepairResult{Reason: RepairRecordWritePending}, RepairEntry{State: RepairEntryWritten}, RepairRecordWritePending, true},
		{"right", RepairResult{Reason: RepairNone}, RepairEntry{State: RepairEntryRight}, RepairNone, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.answer.withEntry(row.entry); got != (RepairResult{Reason: row.reason, MayHaveChanged: row.changed, Entry: row.entry}) {
				t.Fatalf("result = %+v", got)
			}
		})
	}
	// Every other answer stands, and no other cause replaces one.
	for _, reason := range []RepairReason{RepairRepaired, RepairRecordWritePending, RepairBusy, RepairHostRunning, RepairMaintenance,
		RepairOperationOpen, RepairStateUnreadable, RepairBinariesUnavailable, RepairNotStopped, RepairWriteFailed} {
		for _, entry := range []RepairEntry{blocked, reinstall} {
			if got := (RepairResult{Reason: reason}).withEntry(entry); got != (RepairResult{Reason: reason, Entry: entry}) {
				t.Errorf("%s beside %s became %+v", reason, entry.Cause, got)
			}
		}
		// The cancellation is said beside none only.
		if got := (RepairResult{Reason: reason}).withEntry(RepairEntry{Cancelled: true}); got != (RepairResult{Reason: reason}) {
			t.Errorf("%s of a cancelled command became %+v", reason, got)
		}
	}
	for _, entry := range []RepairEntry{{Cause: RepairCauseBusy}, {Cause: RepairCauseMaintenance}, {Cause: RepairCauseNothing},
		{Cause: RepairCauseUnreadable}, {Cause: RepairCauseIncomplete}, {Cancelled: true}, {}} {
		if got := (RepairResult{Reason: RepairNone}).withEntry(entry); got != (RepairResult{Reason: RepairNone, Entry: entry}) {
			t.Errorf("none beside %q became %+v", entry.Cause, got)
		}
	}
}

// The same beside the record service/binding.json.
func TestRepairBindingReason(t *testing.T) {
	alone := RepairEntry{State: RepairEntryWritten, Binding: RepairBindingWritten, Alone: true}
	blocked := RepairEntry{Cause: RepairCauseBlocked, Leaf: RepairBindingLeaf}
	stopped, plain := RepairEntry{State: RepairEntryRight, Cancelled: true}, RepairEntry{State: RepairEntryRight}
	unread := RepairEntry{State: RepairEntryRight, Cause: RepairCauseUnreadable, Binding: RepairBindingRefused}
	for _, row := range []struct {
		name    string
		answer  RepairResult
		entry   RepairEntry
		reason  RepairReason
		changed bool
	}{
		{"O7/written", RepairResult{Reason: RepairNone}, alone, RepairNone, true},
		{"O7/written_refused", RepairResult{Reason: RepairRecordWritePending}, alone, RepairRecordWritePending, true},
		{"O7/blocked", RepairResult{Reason: RepairNone}, blocked, RepairEntryBlocked, false},
		{"O7/blocked_changed", RepairResult{Reason: RepairNone, MayHaveChanged: true}, blocked, RepairNone, true},
		{"O7b/cancelled", RepairResult{Reason: RepairNone}, stopped, RepairNone, false},
		{"O7b/cancelled_changed", RepairResult{Reason: RepairNone, MayHaveChanged: true}, stopped, RepairNone, true},
		{"O7b/unreadable", RepairResult{Reason: RepairNone}, unread, RepairNone, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.answer.withEntry(row.entry); got != (RepairResult{Reason: row.reason, MayHaveChanged: row.changed, Entry: row.entry}) {
				t.Fatalf("result = %+v", got)
			}
		})
	}
	for _, reason := range []RepairReason{RepairRepaired, RepairRecordWritePending, RepairBusy, RepairHostRunning, RepairMaintenance,
		RepairOperationOpen, RepairStateUnreadable, RepairBinariesUnavailable, RepairNotStopped, RepairWriteFailed} {
		if got := (RepairResult{Reason: reason}).withEntry(blocked); got != (RepairResult{Reason: reason, Entry: blocked}) {
			t.Errorf("O7 %s beside the record's leaf became %+v", reason, got)
		}
		if got := (RepairResult{Reason: reason}).withEntry(stopped); got != (RepairResult{Reason: reason, Entry: plain}) {
			t.Errorf("O7b %s of a cancelled command became %+v", reason, got)
		}
	}
}
