//go:build linux || darwin || windows

package trust

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

const (
	handoffDirectorySignature   = "func(dir string, create bool) error"
	handoffTransactionSignature = "func(ctx context.Context, dir, lockName string, fn func() error) error"
	handoffMissingWindows       = "privateDirectory is missing the Windows disjunct"
	handoffReversedWindows      = "privateDirectory checks paths before Windows"
	handoffBypassedDirectory    = "withPrivateTransaction is missing the directory guard"
)

func TestHandoffFirstWindowsGuard(t *testing.T) {
	source, err := os.ReadFile("handoff.go")
	if err != nil {
		t.Fatal("cannot read handoff.go")
	}

	for _, row := range []struct {
		name string
		want string
	}{
		{name: "current"},
		{name: "missing_first", want: handoffMissingWindows},
		{name: "reversed_order", want: handoffReversedWindows},
		{name: "bypassed_transaction", want: handoffBypassedDirectory},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := string(source)
			if row.want != "" {
				input = mutateHandoffGuard(t, input, row.want)
			}
			_, file := parseHandoffGuardSource(t, input)
			if got := checkHandoffFirstGuards(file); got != row.want {
				t.Fatalf("guard check returned %q, want %q", got, row.want)
			}
		})
	}

	for _, row := range []struct {
		name      string
		function  string
		signature string
		want      string
	}{
		{"leading_empty_directory", "privateDirectory", handoffDirectorySignature, "privateDirectory must start with an if returning ReasonStateIO"},
		{"leading_empty_transaction", "withPrivateTransaction", handoffTransactionSignature, "withPrivateTransaction must start with an if returning ReasonStateIO"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := string(source)
			positions, intact := parseHandoffGuardSource(t, input)
			guard := firstHandoffGuard(intact, row.function, row.signature)
			if guard == nil {
				t.Fatalf("could not find intact first guard for %s", row.function)
			}
			start := positions.Position(guard.Pos()).Offset
			_, mutated := parseHandoffGuardSource(t, input[:start]+"; "+input[start:])
			function := handoffGuardFunction(mutated, row.function)
			if function == nil || function.Body == nil || len(function.Body.List) < 2 {
				t.Fatalf("could not find unique %s with two initial statements", row.function)
			}
			empty, ok := function.Body.List[0].(*ast.EmptyStmt)
			if !ok || empty.Implicit || handoffGuardSyntax(function.Body.List[1]) != handoffGuardSyntax(guard) {
				t.Fatalf("%s must begin with an explicit empty statement followed by its intact guard", row.function)
			}
			if got := checkHandoffFirstGuards(mutated); got != row.want {
				t.Fatalf("guard check returned %q, want %q", got, row.want)
			}
			function.Body.List = function.Body.List[1:]
			if issue := checkHandoffFirstGuards(mutated); issue != "" {
				t.Fatalf("removing the leading empty statement must restore both guards: %s", issue)
			}
		})
	}
}

func parseHandoffGuardSource(t *testing.T, source string) (*token.FileSet, *ast.File) {
	t.Helper()
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, "handoff.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal("cannot parse handoff.go input")
	}
	return positions, file
}

func checkHandoffFirstGuards(file *ast.File) string {
	if file.Name.Name != "trust" || !handoffRuntimeImport(file) {
		return "handoff.go must bind runtime to the standard runtime package"
	}
	directory := firstHandoffGuard(file, "privateDirectory", handoffDirectorySignature)
	if directory == nil {
		return "privateDirectory must start with an if returning ReasonStateIO"
	}
	switch handoffGuardSyntax(directory.Cond) {
	case `runtime.GOOS == "windows" || privatePathComponents(dir) != nil`:
	case `privatePathComponents(dir) != nil`:
		return handoffMissingWindows
	case `privatePathComponents(dir) != nil || runtime.GOOS == "windows"`:
		return handoffReversedWindows
	default:
		return "privateDirectory must short-circuit on Windows before checking dir"
	}

	transaction := firstHandoffGuard(file, "withPrivateTransaction", handoffTransactionSignature)
	if transaction == nil {
		return "withPrivateTransaction must start with an if returning ReasonStateIO"
	}
	switch handoffGuardSyntax(transaction.Cond) {
	case `ctx.Err() != nil || filepath.Base(lockName) != lockName || privateDirectory(dir, false) != nil`:
		return ""
	case `ctx.Err() != nil || filepath.Base(lockName) != lockName`:
		return handoffBypassedDirectory
	default:
		return "withPrivateTransaction must check context, basename, and dir without creation"
	}
}

func handoffRuntimeImport(file *ast.File) bool {
	found := false
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return false
		}
		if path == "runtime" {
			if found || (spec.Name != nil && spec.Name.Name != "runtime") {
				return false
			}
			found = true
		} else if spec.Name != nil && spec.Name.Name == "runtime" {
			return false
		}
	}
	return found
}

func firstHandoffGuard(file *ast.File, name, signature string) *ast.IfStmt {
	function := handoffGuardFunction(file, name)
	if function == nil || function.Body == nil || len(function.Body.List) == 0 || handoffGuardSyntax(function.Type) != signature {
		return nil
	}
	guard, ok := function.Body.List[0].(*ast.IfStmt)
	if ok && guard.Init == nil && guard.Else == nil && len(guard.Body.List) == 1 &&
		handoffGuardSyntax(guard.Body.List[0]) == "return ReasonStateIO" {
		return guard
	}
	return nil
}

func handoffGuardFunction(file *ast.File, name string) *ast.FuncDecl {
	var function *ast.FuncDecl
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Recv == nil && fn.Name.Name == name {
			if function != nil {
				return nil
			}
			function = fn
		}
	}
	// The signature, first statement, and absence of an if initializer
	// preclude a local binding shadowing runtime or the guard operands.
	return function
}

// Render only the parsed nodes under test, without comments or source layout.
func handoffGuardSyntax(node ast.Node) string {
	var text strings.Builder
	if err := printer.Fprint(&text, token.NewFileSet(), node); err != nil {
		return ""
	}
	return text.String()
}

func mutateHandoffGuard(t *testing.T, source, mutation string) string {
	t.Helper()
	positions, file := parseHandoffGuardSource(t, source)
	if issue := checkHandoffFirstGuards(file); issue != "" {
		t.Fatalf("cannot mutate intact guards: %s", issue)
	}

	name, signature := "privateDirectory", handoffDirectorySignature
	if mutation == handoffBypassedDirectory {
		name, signature = "withPrivateTransaction", handoffTransactionSignature
	}
	// The intact check above establishes that the first condition is an OR.
	condition := firstHandoffGuard(file, name, signature).Cond.(*ast.BinaryExpr)
	leftStart := positions.Position(condition.X.Pos()).Offset
	leftEnd := positions.Position(condition.X.End()).Offset
	rightStart := positions.Position(condition.Y.Pos()).Offset
	rightEnd := positions.Position(condition.Y.End()).Offset
	switch mutation {
	case handoffMissingWindows:
		return source[:leftStart] + source[rightStart:]
	case handoffReversedWindows:
		return source[:leftStart] + source[rightStart:rightEnd] + source[leftEnd:rightStart] +
			source[leftStart:leftEnd] + source[rightEnd:]
	case handoffBypassedDirectory:
		return source[:leftEnd] + source[rightEnd:]
	default:
		t.Fatal("unknown handoff guard mutation")
		return ""
	}
}
