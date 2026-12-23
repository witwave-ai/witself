//go:build linux || darwin

package main

import (
	"context"
	"debug/buildinfo"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestOutsideCauses(t *testing.T) {
	dir := t.TempDir()
	for _, row := range []struct {
		name, script string
		want         int
	}{
		{"missing", "", didNotStart},
		{"signal", "kill -TERM $$", stopped},
		{"exit", "exit 7", 7},
		{"overflow", "dd if=/dev/zero bs=1048576 count=9 2>/dev/null; exit 7", stopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(dir, row.name)
			if row.script != "" {
				must(t, os.WriteFile(path, []byte("#!/bin/sh\n"+row.script+"\n"), 0700))
			}
			if _, status := outside(t.Context(), dir, path); status != row.want {
				t.Fatalf("got status %d, want %d", status, row.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, status := outside(ctx, dir, "sh", "-c", "exit 7"); status != stopped {
		t.Fatal("lost cancellation before start")
	}
}

func TestCallerCauses(t *testing.T) {
	f := fixtureFor(t, 0)
	f.advance(0, 2)
	exe, err := os.Executable()
	must(t, err)
	for _, name := range []string{"git", "cosign", "gh", builder, ceremony} {
		for _, status := range []int{didNotStart, stopped, 7} {
			detail := "was stopped; run the same command again"
			label := "stopped"
			switch status {
			case didNotStart:
				label = "missing"
				detail = "did not start; check that it is installed and on PATH"
				if name == builder || name == ceremony {
					detail = "did not start; check that it is installed and executable in " + quote(filepath.Dir(exe))
				}
			case 7:
				label = "exit"
			}
			t.Run(name+"/"+label, func(t *testing.T) {
				g := f.clone(t)
				step := 0
				if name == ceremony {
					step = 3
				} else {
					g.dir = t.TempDir()
				}
				p := programs{g.run, func() time.Time { return g.now }, func() ([]trust.PublicKey, error) { return nil, nil }, g.record}
				p.run = func(ctx context.Context, dir, program string, args ...string) ([]byte, int) {
					if filepath.Base(program) == name && (name != "gh" || args[0] == "attestation") {
						return nil, status
					}
					return g.run(ctx, dir, program, args...)
				}
				err := p.execute(t.Context(), g.step(step), io.Discard)
				if status == 7 {
					code := map[string]string{"git": "commit_not_on_main", "cosign": "evidence", "gh": "evidence", builder: "document", ceremony: "signature"}[name]
					got := refusal(t, err, code)
					if name == ceremony && !strings.Contains(got, "same signature") {
						t.Fatal("misdiagnosed a valid signature after assembler failure")
					}
				} else {
					refusal(t, err, "outside_program", name+" "+detail)
				}
			})
		}
	}
}

func TestFileAndProgramDiagnostics(t *testing.T) {
	f := fixtureFor(t, 0)
	exe, err := os.Executable()
	must(t, err)
	for _, name := range []string{builder, ceremony} {
		w := owner{programs: programs{record: func(path string) (*debug.BuildInfo, error) {
			if filepath.Base(path) == name {
				return buildinfo.ReadFile(filepath.Join(f.dir, name))
			}
			return f.record(path)
		}}}
		refusal(t, w.checkPrograms(), "tools", name+" is not in "+quote(filepath.Dir(exe)), "put it there or start", "real path instead of a link")
	}
	f.advance(0, 0)
	for _, reason := range []error{syscall.ENOSPC, syscall.EACCES} {
		path := f.path(".new-123", checks)
		refusal(t, fileError(path, &os.PathError{Op: "write", Path: path, Err: reason}), "file", quote(checks), reason.Error(), "correct this and retry")
	}
	must(t, os.Chmod(f.path("files"), 0755))
	f.refuse("file", f.step(0), quote(f.path("files")), "directory mode must be 0700", "correct this and retry")
	must(t, os.Chmod(f.path("files"), 0700))
	f.advance(0, 0)
	doc, err := trust.ParseComponentSet(load(t, f.path("document", docFile)))
	must(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := owner{doc: doc, ctx: ctx, work: f.path()}
	refusal(t, w.extract(), "outside_program", "extraction was stopped; run the same command again")
	w.ctx = t.Context()
	must(t, os.WriteFile(f.path("files", names[6]), []byte("damage"), 0600))
	refusal(t, w.extract(), "document", "could not extract "+quote(names[6]), string(trust.ExtractArchiveSize), "check for free disk space and retry")
}

func TestSignatureAdvice(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	f.advance(0, 1)
	sheet, err := f.execute(f.step(2))
	must(t, err)
	doc := f.path("document", docFile)
	id, digest := f.pub(3).KeyID, sum(load(t, doc))
	containsAll(t, sheet, id, digest, quote(doc))
	path := filepath.Join(f.dir, "signature")
	args := f.args("finish", "--signature", path)
	f.refuse("signature", args, quote(path)+" is missing", "384 raw bytes")
	for _, n := range []int{383, 385, 384} {
		must(t, os.WriteFile(path, make([]byte, n), 0600))
		if n == 384 {
			f.refuse("signature", args, quote(path)+" is not a signature", quote(f.path("inputs", releaseFile))+" (key ID "+id+")", quote(doc)+" (SHA-256 "+digest+")")
		} else {
			f.refuse("signature", args, quote(path)+" is "+strconv.Itoa(n)+" bytes", "384 raw bytes")
		}
	}
	f.advance(3, 3)
}

// Inspect registration without sending a hangup to the test runner.
func TestHangupRegistration(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	must(t, err)
	var registered bool
	ast.Inspect(f, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		fn, ok := call.Fun.(*ast.SelectorExpr)
		if ok && fn.Sel.Name == "NotifyContext" {
			for _, arg := range call.Args {
				if name, ok := arg.(*ast.SelectorExpr); ok && name.Sel.Name == "SIGHUP" {
					registered = true
				}
			}
		}
		return true
	})
	if !registered {
		t.Fatal("hangup does not cancel the command context")
	}
}
