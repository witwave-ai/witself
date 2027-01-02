package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/version"
)

const updateHelperCall = "localcell.DispatchUpdateProcessHelper(context.Background())"

func TestCLIUpdateHelperFirstStatement(t *testing.T) {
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
			t.Fatal("the first CLI main statement must dispatch the update helper")
		}
		return
	}
	t.Fatal("CLI main declaration is missing")
}

func TestCLIUpdateHelperOrdinaryArguments(t *testing.T) {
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
	if err := os.WriteFile(predecessor, bytes.Replace(source, []byte(updateHelperCall), nil, 1), 0o600); err != nil {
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
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		args := append([]string{"build", "-p=2", "-buildvcs=false", "-o", binary}, options...)
		if err := exec.CommandContext(ctx, "go", append(args, ".")...).Run(); err != nil {
			t.Fatalf("could not build the CLI comparison fixture: %v", err)
		}
		return binary
	}
	withCall := build("witself")
	withoutCall := build("witself-before-dispatch", "-overlay="+overlayPath)

	t.Run("version", func(t *testing.T) {
		before := runCLIUpdateHelperArgument(t, withoutCall, "--version")
		if got := runCLIUpdateHelperArgument(t, withCall, "--version"); got != before || got.code != 0 || got.stderr != "" || got.stdout != version.String("witself")+"\n" {
			t.Fatal("ordinary CLI version differs from the program without the helper call")
		}
	})
	t.Run("longer_word", func(t *testing.T) {
		const longerWord = "--localcell-update-execx"
		before := runCLIUpdateHelperArgument(t, withoutCall, longerWord)
		if got := runCLIUpdateHelperArgument(t, withCall, longerWord); got != before || got.code != 2 || got.stdout != "" || !strings.HasPrefix(got.stderr, "witself: unknown command \""+longerWord+"\"\n") {
			t.Fatal("the longer helper word must be the ordinary unknown CLI argument")
		}
	})
}

type cliUpdateHelperResult struct {
	code           int
	stdout, stderr string
}

func runCLIUpdateHelperArgument(t *testing.T, binary, argument string) cliUpdateHelperResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, argument)
	command.Dir = t.TempDir()
	command.Env = []string{
		"HOME=" + t.TempDir(), "WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir(),
		"XDG_CONFIG_HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	code := 0
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if ctx.Err() != nil || !errors.As(err, &exit) {
			t.Fatal("could not run the CLI comparison fixture")
		}
		code = exit.ExitCode()
	}
	return cliUpdateHelperResult{code, stdout.String(), stderr.String()}
}
