package main

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/version"
)

const (
	markerName    = "WITSELF_HOST_HANDOVER"
	markerRefusal = "witself-service-host: start refused: handover_marker\n"
)

func checkMarkerRun(t *testing.T, args []string, code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	got := run(args, &out, &errOut)
	assertHostResult(t, hostResult{got, out.String(), errOut.String()}, code, stdout, stderr)
	if _, ok := os.LookupEnv(markerName); ok {
		t.Fatal("run left the handover marker in the Go environment")
	}
}

func TestHostMarker(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "")
	if os.Unsetenv("WITSELF_RUNTIME") != nil {
		t.Fatal("could not clear fixture runtime")
	}
	for _, row := range []struct{ name, value string }{
		{"empty", ""},
		{"other", "0"},
		{"leading_zero", "01"},
		{"trailing_space", "1 "},
		{"unexpected", "x"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv(markerName, row.value)
			checkMarkerRun(t, []string{"bad-argument"}, 6, "", markerRefusal)
		})
	}

	precedence := []struct {
		name string
		args []string
	}{
		{"version", []string{"--version"}},
		{"argument", []string{"bad-argument"}},
		{"runtime", nil},
	}
	for _, row := range precedence {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv(markerName, "x")
			checkMarkerRun(t, row.args, 6, "", markerRefusal)
		})
	}
	for _, name := range []string{"one", "absent"} {
		t.Run(name, func(t *testing.T) {
			for _, row := range []struct {
				name           string
				args           []string
				code           int
				stdout, stderr string
			}{
				{"version", []string{"--version"}, 0, version.String("witself-service-host") + "\n", ""},
				{"argument", []string{"bad-argument"}, 3, "", invalidArguments},
				{"runtime", nil, 4, "", runtimeRequired},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Setenv(markerName, "1")
					if name == "absent" && os.Unsetenv(markerName) != nil {
						t.Fatal("could not clear fixture marker")
					}
					if row.name == "version" && runtime.GOOS == "windows" {
						row.code, row.stdout, row.stderr = 3, "", invalidArguments
					}
					checkMarkerRun(t, row.args, row.code, row.stdout, row.stderr)
				})
			}
		})
	}
	t.Run("built", func(t *testing.T) {
		host := buildHost(t)
		for _, row := range precedence {
			t.Run(row.name, func(t *testing.T) {
				checkBuiltMarker(t, host, "x", row.args)
			})
		}
		t.Run("empty", func(t *testing.T) {
			checkBuiltMarker(t, host, "", []string{"--version"})
		})
	})
}

func checkBuiltMarker(t *testing.T, host, value string, args []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hostHangLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, host, args...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(hostEnvironment(t, ""), markerName+"="+value)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatal("marker refusal exceeded the execution bound")
	}
	assertHostResult(t, hostResult{hostExitCode(t, err), stdout.String(), stderr.String()}, 6, "", markerRefusal)
}

func TestHostHandoverSource(t *testing.T) {
	t.Run("production", func(t *testing.T) {
		paths, err := filepath.Glob("*.go")
		if err != nil {
			t.Fatal("could not select service host source files")
		}
		fset := token.NewFileSet()
		var files []*ast.File
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatal("could not parse service host source file")
			}
			files = append(files, file)
		}
		if err := checkMarkerEntrySource(fset, files); err != nil {
			t.Fatal(err)
		}
		if err := checkHandoverExecutionSource(fset, files); err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if checkHostStopSource(fset, file) {
				return
			}
		}
		t.Fatal("stop notification must cancel on receipt and unregister before quitting and joining")
	})

	for _, row := range []struct{ name, from, to string }{
		{"constant_name", "const handoverMarker", "const anotherMarker"},
		{"constant_value", markerName, "WITSELF_OTHER"},
		{"alias", "key := handoverMarker", `key := "different"`},
		{"lookup", "os.LookupEnv(key)", "lookup(key)"},
		{"first", "key := handoverMarker", "touch(); key := handoverMarker"},
		{"unset", "os.Unsetenv(key) != nil", "false"},
		{"empty", "value != \"1\"", "(value != \"1\" && value != \"\")"},
		{"pipe", "signal.Notify(pipe, syscall.SIGPIPE)", "touch()"},
		{"early_code", "return 6", "return 3"},
		{"forward", "launch(stderr, marked)", "launch(stderr, false)"},
		{"second_lookup", "return launch(stderr, marked)", "_, _ = os.LookupEnv(key); return launch(stderr, marked)"},
		{"literal_in_init", "func run(", "func init() { os.LookupEnv(`" + markerName + "`) }; func run("},
		{"alias_in_init", "func run(", "func init() { os.LookupEnv(handoverMarker) }; func run("},
	} {
		t.Run(row.name, func(t *testing.T) {
			fset := token.NewFileSet()
			source := "package main\nconst handoverMarker = \"" + markerName + "\"\n" +
				"func run(args []string, stdout, stderr io.Writer) int {\n" + markerEntryPrefix +
				"\nreturn launch(stderr, marked)\n}\n" +
				"func handOver() { _ = append(os.Environ(), handoverMarker+\"=1\") }\n"
			parse := func(text string) *ast.File {
				file, err := parser.ParseFile(fset, "control.go", text, 0)
				if err != nil {
					t.Fatal("marker source control must parse")
				}
				return file
			}
			if err := checkMarkerEntrySource(fset, []*ast.File{parse(source)}); err != nil {
				t.Fatalf("marker source control rejected its intact example: %v", err)
			}
			if !strings.Contains(source, row.from) {
				t.Fatal("marker source control did not find its mutation site")
			}
			mutated := parse(strings.Replace(source, row.from, row.to, 1))
			if checkMarkerEntrySource(fset, []*ast.File{mutated}) == nil {
				t.Fatal("marker source control accepted a mutation")
			}
		})
	}
}

const markerEntryPrefix = `key := handoverMarker
value, marked := os.LookupEnv(key)
if marked && (os.Unsetenv(key) != nil || value != "1") {
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	defer signal.Stop(pipe)
	_, _ = fmt.Fprintln(stderr, "witself-service-host: start refused: handover_marker")
	return 6
}`

func checkMarkerEntrySource(fset *token.FileSet, files []*ast.File) error {
	var entry *ast.FuncDecl
	var declaration *ast.ValueSpec
	var literalCount, identifierCount int
	for _, file := range files {
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil && decl.Name.Name == "run" {
					entry = decl
				}
			case *ast.GenDecl:
				if decl.Tok == token.CONST {
					for _, spec := range decl.Specs {
						value := spec.(*ast.ValueSpec)
						if len(value.Names) == 1 && value.Names[0].Name == "handoverMarker" {
							declaration = value
						}
					}
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.Ident:
				if node.Name == "handoverMarker" {
					identifierCount++
				}
			case *ast.BasicLit:
				if value, err := strconv.Unquote(node.Value); node.Kind == token.STRING && err == nil && value == markerName {
					literalCount++
				}
			}
			return true
		})
	}
	if declaration == nil || len(declaration.Values) != 1 ||
		sourceText(fset, declaration.Values[0]) != `"`+markerName+`"` ||
		literalCount != 1 || identifierCount != 3 {
		return errors.New("marker name must come from one constant with one use each in run and handOver")
	}
	if entry == nil || entry.Body == nil || len(entry.Body.List) < 4 {
		return errors.New("run is missing the marker gate and launch")
	}
	body := entry.Body.List
	got := []string{sourceText(fset, body[0]), sourceText(fset, body[1]), sourceText(fset, body[2])}
	if strings.Join(got, "\n") != markerEntryPrefix {
		return errors.New("run must remove and validate the marker before inspecting the arguments or runtime")
	}
	alias := body[0].(*ast.AssignStmt).Lhs[0].(*ast.Ident).Name
	for _, stmt := range body[3:] {
		found := false
		ast.Inspect(stmt, func(node ast.Node) bool {
			if id, ok := node.(*ast.Ident); ok && id.Name == alias {
				found = true
			}
			return !found
		})
		if found {
			return errors.New("run must use the marker key only to look it up and unset it at the gate")
		}
	}
	if sourceText(fset, body[len(body)-1]) != "return launch(stderr, marked)" {
		return errors.New("run must pass marker presence to launch")
	}
	return nil
}

func sourceText(fset *token.FileSet, node ast.Node) string {
	var out bytes.Buffer
	if format.Node(&out, fset, node) != nil {
		return ""
	}
	return out.String()
}

func TestHostStopSource(t *testing.T) {
	t.Run("production", func(t *testing.T) {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "launch_linux.go", nil, 0)
		if err != nil || !checkHostStopSource(fset, file) {
			t.Fatal("stop notification must cancel on receipt and unregister before quitting and joining")
		}
	})
	for _, row := range []struct{ name, from, to string }{
		{"cancel", "cancel()", "touch()"},
		{"stop", "signal.Stop(stops)", "touch()"},
		{"quit", "close(quit)", "touch()"},
		{"join", "<-done", "touch()"},
		{"order", "signal.Stop(stops)\n\t\tclose(quit)", "close(quit)\n\t\tsignal.Stop(stops)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fset := token.NewFileSet()
			parse := func(body string) *ast.File {
				code := "package main\nfunc notifyStops(cancel context.CancelFunc) (<-chan os.Signal, func()) " + body
				file, err := parser.ParseFile(fset, "control.go", code, 0)
				if err != nil {
					t.Fatal("stop source control must parse")
				}
				return file
			}
			if !checkHostStopSource(fset, parse(stopReceiverBody)) {
				t.Fatal("stop source control rejected its intact example")
			}
			if !strings.Contains(stopReceiverBody, row.from) {
				t.Fatal("stop source control did not find its mutation site")
			}
			if checkHostStopSource(fset, parse(strings.Replace(stopReceiverBody, row.from, row.to, 1))) {
				t.Fatal("stop source control accepted a mutation")
			}
		})
	}
}

const stopReceiverBody = `{
	stops := make(chan os.Signal, 1)
	quit := make(chan struct{})
	done := make(chan struct{})
	signal.Notify(stops, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		defer close(done)
		select {
		case <-stops:
			cancel()
		case <-quit:
		}
	}()
	return stops, sync.OnceFunc(func() {
		signal.Stop(stops)
		close(quit)
		<-done
	})
}`

func checkHostStopSource(fset *token.FileSet, file *ast.File) bool {
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "notifyStops" && fn.Recv == nil && fn.Body != nil {
			return sourceText(fset, fn.Body) == stopReceiverBody
		}
	}
	return false
}

const handoverExecutionBody = `{
	stopped := ctx.Err() != nil
	select {
	case <-stops:
		stopped = true
	default:
	}
	if stopped {
		return nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var saved unix.Sigset_t
	if unix.PthreadSigmask(unix.SIG_SETMASK, &unix.Sigset_t{}, &saved) != nil {
		return trust.ReasonHandoverFailed
	}
	defer func() { _ = unix.PthreadSigmask(unix.SIG_SETMASK, &saved, nil) }()
	if protectDescriptors(unix.CloseRange) != nil {
		return trust.ReasonHandoverFailed
	}
	if hostentry.RestoreStopDefaults() != nil {
		return trust.ReasonHandoverFailed
	}
	_ = execute(host, os.Args, append(os.Environ(), handoverMarker+"=1"))
	return trust.ReasonHandoverFailed
}`

const launchHandoverBranch = `if start.Handover != "" {
	end()
	return finish(ctx, stderr, false, handOver(ctx, stops, start.Handover, syscall.Exec))
}`

func checkHandoverExecutionSource(fset *token.FileSet, files []*ast.File) error {
	var execution *ast.FuncDecl
	launchers, execs, calls := 0, 0, 0
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil {
				continue
			}
			switch fn.Name.Name {
			case "handOver":
				execution = fn
			case "launch":
				if checkLinuxHandoverOrder(fset, fn.Body.List) {
					launchers++
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if receiver, ok := node.X.(*ast.Ident); ok && receiver.Name == "syscall" && node.Sel.Name == "Exec" {
					execs++
				}
			case *ast.CallExpr:
				if callee, ok := node.Fun.(*ast.Ident); ok && callee.Name == "handOver" {
					calls++
				}
			}
			return true
		})
	}
	if launchers != 1 || execs != 1 || calls != 1 {
		return errors.New("one handover must end stop notification and pass syscall.Exec before checking identity or building a cell")
	}
	if execution == nil || sourceText(fset, execution.Body) != handoverExecutionBody {
		return errors.New("handover must check both stop sources, prepare the thread, descriptors and stop signals, and execute with the original vector and environment")
	}
	return nil
}

func checkLinuxHandoverOrder(fset *token.FileSet, statements []ast.Stmt) bool {
	notification, guard, branch, identity, cell := -1, -1, -1, -1, -1
	for i, stmt := range statements {
		switch text := sourceText(fset, stmt); {
		case text == "stops, end := notifyStops(cancel)":
			notification = i
		case text == "defer func() { _ = start.Close() }()":
			guard = i
		case text == launchHandoverBranch:
			branch = i
		case strings.HasPrefix(text, "if id, ok := os.LookupEnv(localcell.ServiceInstallationEnvironment);"):
			if identity >= 0 {
				return false
			}
			identity = i
		case text == "cell, err := localcell.New(start.Config)":
			if cell >= 0 {
				return false
			}
			cell = i
		}
	}
	if notification < 0 || notification >= guard || guard >= branch || branch >= identity || identity >= cell {
		return false
	}
	for _, stmt := range statements[:branch] {
		early := false
		ast.Inspect(stmt, func(node ast.Node) bool {
			if early {
				return false
			}
			switch node := node.(type) {
			case *ast.SelectorExpr:
				pkg, ok := ast.Unparen(node.X).(*ast.Ident)
				early = ok && pkg.Name == "localcell" && (node.Sel.Name == "ServiceInstallationEnvironment" || node.Sel.Name == "New")
			case *ast.BasicLit:
				value, err := strconv.Unquote(node.Value)
				early = node.Kind == token.STRING && err == nil && value == localcell.ServiceInstallationEnvironment
			}
			return !early
		})
		if early {
			return false
		}
	}
	return true
}

func TestHostHandoverExecutionSourceControls(t *testing.T) {
	source := "package main\nfunc handOver() " + handoverExecutionBody + "\n" + `func launch() {
	stops, end := notifyStops(cancel)
	defer func() { _ = start.Close() }()
	` + launchHandoverBranch + `
	if id, ok := os.LookupEnv(localcell.ServiceInstallationEnvironment); ok && id != current {
		return 6
	}
	cell, err := localcell.New(start.Config)
}
`
	for _, row := range []struct{ name, from, to string }{
		{"context", "stopped := ctx.Err() != nil", "stopped := false"},
		{"buffer", "case <-stops:", "case <-other:"},
		{"stop_before_thread", "runtime.LockOSThread()", "touch()"},
		{"restore", "&saved, nil", "nil, nil"},
		{"mask", "&unix.Sigset_t{}, &saved", "nil, &saved"},
		{"sweep", "protectDescriptors(unix.CloseRange)", "skipSweep()"},
		{"stop_defaults", "hostentry.RestoreStopDefaults()", "skipDefaults()"},
		{"argv", "os.Args,", "[]string{host},"},
		{"environment", "os.Environ()", "[]string{}"},
		{"marker", "handoverMarker+\"=1\"", "\"other=1\""},
		{"exec", "syscall.Exec))", "anotherExec))"},
		{"second_exec", "cell, err :=", "_ = syscall.Exec; cell, err :="},
		{"end", "end()", "cancel()"},
		{"identity_first", launchHandoverBranch, "if id, ok := os.LookupEnv(localcell.ServiceInstallationEnvironment); ok { return 6 }; " + launchHandoverBranch},
		{"identity_alias_first", launchHandoverBranch, "key := localcell.ServiceInstallationEnvironment; _ = os.Getenv(key); " + launchHandoverBranch},
		{"identity_literal_first", launchHandoverBranch, "_ = os.Getenv(" + strconv.Quote(localcell.ServiceInstallationEnvironment) + "); " + launchHandoverBranch},
		{"cell_first", launchHandoverBranch + "\n\tif id", "cell, err := localcell.New(start.Config)\n\t" + launchHandoverBranch + "\n\tif id"},
		{"cell_nested_first", launchHandoverBranch, "if _, err := (localcell.New)(start.Config); err != nil { return 6 }; " + launchHandoverBranch},
	} {
		t.Run(row.name, func(t *testing.T) {
			fset := token.NewFileSet()
			check := func(text string) error {
				file, err := parser.ParseFile(fset, "control.go", text, 0)
				if err != nil {
					t.Fatal("execution source control must parse")
				}
				return checkHandoverExecutionSource(fset, []*ast.File{file})
			}
			if err := check(source); err != nil {
				t.Fatalf("execution source control rejected its intact example: %v", err)
			}
			mutated := strings.Replace(source, row.from, row.to, 1)
			if mutated == source || check(mutated) == nil {
				t.Fatal("execution source control did not reject its mutation")
			}
		})
	}
}
