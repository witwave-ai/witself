package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/witwave-ai/witself/internal/version"
)

const updateHelperCall = "localcell.DispatchUpdateProcessHelper(context.Background())"

func TestHostUpdateHelperFirstStatement(t *testing.T) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "main.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "main" {
			continue
		}
		var first bytes.Buffer
		if len(fn.Body.List) == 0 || format.Node(&first, files, fn.Body.List[0]) != nil || first.String() != updateHelperCall {
			t.Fatal("the first service host main statement must dispatch the update helper")
		}
		return
	}
	t.Fatal("service host main declaration is missing")
}

func TestHostUpdateHelperOrdinaryArguments(t *testing.T) {
	dir := t.TempDir()
	mainPath, err := filepath.Abs("main.go")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(source, []byte(updateHelperCall)) != 1 {
		t.Fatal("could not isolate the dispatch call for the comparison build")
	}
	predecessor := filepath.Join(dir, "main.go")
	source = bytes.Replace(source, []byte(updateHelperCall), nil, 1)
	source = bytes.Replace(source, []byte(`"context"`), nil, 1)
	if err := os.WriteFile(predecessor, source, 0o600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(struct{ Replace map[string]string }{map[string]string{mainPath: predecessor}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	build := func(name string, options ...string) string {
		t.Helper()
		binary := filepath.Join(dir, name)
		ctx, cancel := context.WithTimeout(t.Context(), hostBuildLimit)
		defer cancel()
		args := append([]string{"build", "-p=2", "-buildvcs=false", "-o", binary}, options...)
		command := exec.CommandContext(ctx, "go", append(args, ".")...)
		command.Env = append(hostGoEnvironment(t), "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
		if err := command.Run(); err != nil {
			t.Fatalf("could not build the service host comparison fixture: %v", err)
		}
		return binary
	}
	withCall := build("witself-service-host")
	withoutCall := build("witself-service-host-before-dispatch", "-overlay="+overlayPath)

	t.Run("version", func(t *testing.T) {
		before := runHost(t, withoutCall, "wrong", "--version")
		assertHostResult(t, before, 0, version.String("witself-service-host")+"\n", "")
		if runHost(t, withCall, "wrong", "--version") != before {
			t.Fatal("ordinary service host version differs from the program without the helper call")
		}
	})
	t.Run("longer_word", func(t *testing.T) {
		const longerWord = "--localcell-update-execx"
		before := runHost(t, withoutCall, "local", longerWord)
		assertHostResult(t, before, 3, "", invalidArguments)
		if runHost(t, withCall, "local", longerWord) != before {
			t.Fatal("the longer helper word must be the ordinary invalid service host argument")
		}
	})
}
