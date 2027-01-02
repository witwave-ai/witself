package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// On Windows only providerCommandContext also ends what a stopped client
// started, so no client may start in another way.
func TestClientsStartOnlyThroughProviderCommand(t *testing.T) {
	// These start Witself itself or a tool of the system, never a client.
	want := []string{
		"installerProcess", "launchBrowser", "newTUIClipboard", "newTUIConsole",
		"openTUIConsoleBrowser", "runHookForegroundFlush", "runManagedHooksWithElevationAtHome",
		"runOwnedManagedHooksWithElevation", "startBackgroundAutomaticCuratorIfPending", "startBackgroundFlush",
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			starter := name
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				starter = declaration.Name.Name
			case *ast.GenDecl:
				if value, ok := declaration.Specs[0].(*ast.ValueSpec); ok {
					starter = value.Names[0].Name
				}
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				if use, ok := node.(*ast.SelectorExpr); ok && (use.Sel.Name == "Command" || use.Sel.Name == "CommandContext") {
					if from, ok := use.X.(*ast.Ident); ok && from.Name == "exec" {
						got = append(got, starter)
					}
				}
				return true
			})
		}
	}
	slices.Sort(got)
	if got = slices.Compact(got); !slices.Equal(got, want) {
		t.Errorf("functions that call exec.Command or exec.CommandContext:\n got %q\nwant %q\na client has to start through providerCommandContext", got, want)
	}
}

// The number of an ended program can already belong to another one.
func TestProviderCommandStopAfterItsEnd(t *testing.T) {
	cmd := providerCommandContext(context.Background(), writeTestProgram(t, filepath.Join(t.TempDir(), "client"), "#!/bin/sh\nexit 0\n"))
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Cancel(); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("stop after the end = %v, want %v", err, os.ErrProcessDone)
	}
}
