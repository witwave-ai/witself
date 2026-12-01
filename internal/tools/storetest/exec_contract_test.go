//go:build !windows

package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestExecPassthroughDoesOnlyRoutingBeforeExec(t *testing.T) {
	entry := execContractFunction(t, "exec_unix.go", "runExec")
	replace := execContractFirstCall(entry.Body, "syscall.Exec")
	if replace == nil {
		t.Fatal("unrouted execution must replace the runner process")
	}
	var goflagsLookup *ast.CallExpr
	ast.Inspect(entry.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || call.Pos() >= replace.End() {
			return true
		}
		switch execContractCallName(call) {
		case "routeArgs", "packageAtWorkingDirectory", "execFailure", "failf":
			return true
		case "hasModfileFlag":
			if goflagsLookup == nil {
				goflagsLookup = execContractGOFLAGSLookup(call)
				if goflagsLookup != nil {
					return true
				}
			}
		case "os.Getenv":
			if call == goflagsLookup {
				return true
			}
		case "syscall.Exec":
			if call == replace {
				return true
			}
		case "os.Environ":
			// Exec passes the inherited environment to the replacement process.
			if len(replace.Args) == 3 && call == replace.Args[2] && len(call.Args) == 0 {
				return true
			}
		}
		t.Fatal("unrouted execution did work before replacing the process")
		return false
	})
	if goflagsLookup == nil {
		t.Fatal("unrouted execution must check GOFLAGS before replacing the process")
	}
}

func execContractGOFLAGSLookup(check *ast.CallExpr) *ast.CallExpr {
	if len(check.Args) != 1 {
		return nil
	}
	lookup, ok := check.Args[0].(*ast.CallExpr)
	if !ok || execContractCallName(lookup) != "os.Getenv" || len(lookup.Args) != 1 {
		return nil
	}
	argument, ok := lookup.Args[0].(*ast.BasicLit)
	if !ok {
		return nil
	}
	value, err := strconv.Unquote(argument.Value)
	if err != nil || value != "GOFLAGS" {
		return nil
	}
	return lookup
}

func TestExecParentDeathThreadScope(t *testing.T) {
	startProcess := execContractFunction(t, "exec_process_unix.go", "startProcess")
	var lifetime *ast.BlockStmt
	ast.Inspect(startProcess.Body, func(node ast.Node) bool {
		goroutine, ok := node.(*ast.GoStmt)
		if !ok {
			return true
		}
		worker, ok := goroutine.Call.Fun.(*ast.FuncLit)
		if ok && execContractCall(worker.Body, "cmd.Start") != token.NoPos &&
			execContractCall(worker.Body, "cmd.Wait") != token.NoPos {
			lifetime = worker.Body
		}
		return false
	})
	if lifetime == nil {
		t.Fatal("worker start and wait must run in the same goroutine")
	}
	lock := execContractCall(lifetime, "runtime.LockOSThread")
	start := execContractCall(lifetime, "cmd.Start")
	wait := execContractCall(lifetime, "cmd.Wait")
	if lock == token.NoPos || lock >= start || start >= wait {
		t.Fatal("worker goroutine must lock its OS thread before starting the process")
	}
	var unlock token.Pos
	ast.Inspect(lifetime, func(node ast.Node) bool {
		if deferred, ok := node.(*ast.DeferStmt); ok && execContractCallName(deferred.Call) == "runtime.UnlockOSThread" {
			unlock = deferred.Pos()
		}
		return true
	})
	if unlock == token.NoPos || lock >= unlock || unlock >= start {
		t.Fatal("worker goroutine must keep its OS thread locked until the wait completes")
	}
}

func TestExecAccountsOriginalEventBeforeRendering(t *testing.T) {
	accept := execContractFunction(t, "exec_stream_unix.go", "accept")
	decode := execContractCall(accept.Body, "ParseEvent")
	account := execContractCall(accept.Body, "Add")
	render := execContractCall(accept.Body, "observeRecord")
	if decode == token.NoPos || account == token.NoPos || render == token.NoPos || decode >= account || account >= render {
		t.Fatal("runner must account for the converter event before rendering it")
	}
}

const execContractPackage = "example.test/fixture"

func newExecContractStream() *eventStream {
	return &eventStream{accounting: NewAccounting(execContractPackage, []string{"TestOne"}, 23)}
}

func TestExecConverterAcceptsRecordAtLimit(t *testing.T) {
	stream := newExecContractStream()
	start := []byte(`{"Action":"start","Package":"example.test/fixture"}`)
	_, _ = stream.Write(start)
	padding := bytes.Repeat([]byte{' '}, maxRecord-len(start))
	_, _ = stream.Write(append(padding, '\n'))
	if stream.err != nil || !stream.accounting.packageSeen {
		t.Fatal("converter refused a valid record at the size limit")
	}
}

func TestExecConverterRejectsOversizedFragmentedRecord(t *testing.T) {
	stream := newExecContractStream()
	chunk := bytes.Repeat([]byte{' '}, maxRecord/2+1)
	_, _ = stream.Write(chunk)
	_, _ = stream.Write(chunk)
	if stream.err == nil || stream.err.Error() != "store-runner: FAIL converter: event exceeds size limit" {
		t.Fatal("converter did not bound a record split across writes")
	}
}

func TestExecConverterAcceptsFinalRecordWithoutNewline(t *testing.T) {
	stream := newExecContractStream()
	_, _ = stream.Write([]byte(`{"Action":"start","Package":"example.test/fixture"}
{"Action":"output","Package":"example.test/fixture","Output":"-test.shuffle 23\n"}
{"Action":"run","Package":"example.test/fixture","Test":"TestOne"}
{"Action":"pass","Package":"example.test/fixture","Test":"TestOne"}
{"Action":"pass","Package":"example.test/fixture"}`))
	if _, err := stream.finish(0, true); err != nil {
		t.Fatal("converter lost an unterminated final JSON record")
	}
}

func TestExecConverterRefusesUnconvertedFrameBytes(t *testing.T) {
	stream := newExecContractStream()
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Output":"\u0016fixture frame"}`))
	if _, err := stream.finish(0, true); err == nil || err.Error() != "store-runner: FAIL events: unconverted frame at event 1" {
		t.Fatal("converter frame marker reached accounting altered or was dropped")
	}
}

func TestExecCoveragePercentageSpansOutputEvents(t *testing.T) {
	stream := newExecContractStream()
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Output":"coverage: 12."}`))
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Output":"5% of statements\n"}`))
	if stream.percentage != "12.5" {
		t.Fatal("worker coverage percentage was lost across converter records")
	}
}

func TestExecConverterPreservesExitAheadOfBrokenPipe(t *testing.T) {
	err := converterFailure(processResult{status: 17, ioFailed: true}, errors.New("fixture pipe error"))
	if err == nil || err.Error() != "store-runner: FAIL converter: exited 17" {
		t.Fatal("converter exit status was replaced by its pipe error")
	}
}

func TestExecWorkerSignalObservation(t *testing.T) {
	signal := syscall.SIGKILL
	stream := newExecContractStream()
	err := workerFailure(processResult{status: 128 + int(signal), signal: signal}, stream, nil)
	if err == nil || err.Error() != "store-runner: FAIL worker ended by "+signal.String() {
		t.Fatal("worker signal observation was not reported")
	}
}

func TestExecWorkerSuccessDoesNotInferPanic(t *testing.T) {
	stream := newExecContractStream()
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Output":"panic: fixture output\n"}`))
	if err := workerFailure(processResult{}, stream, nil); err != nil {
		t.Fatal("successful worker output was treated as an observed failure")
	}
}

func TestExecUnshuffledWorkerStillChecksFailureStatus(t *testing.T) {
	stream := newExecContractStream()
	stream.accounting.seedText = ""
	_, _ = stream.Write([]byte(`{"Action":"start","Package":"example.test/fixture"}
{"Action":"run","Package":"example.test/fixture","Test":"TestOne"}
{"Action":"pass","Package":"example.test/fixture","Test":"TestOne"}
{"Action":"fail","Package":"example.test/fixture"}
`))
	if _, err := stream.finish(3, false); err == nil || !strings.Contains(err.Error(), "worker exited 3 after every test passed") {
		t.Fatal("unshuffled worker bypassed accounting of its exit status")
	}
}

func TestExecAtomicPublishReplacesInode(t *testing.T) {
	dir := t.TempDir()
	previous := filepath.Join(dir, "previous")
	output := filepath.Join(dir, "output")
	if err := os.WriteFile(output, []byte("old contents\n"), 0o600); err != nil {
		t.Fatal("could not create the prior output")
	}
	if err := os.Link(output, previous); err != nil {
		t.Fatal("could not keep a hard link to the prior output")
	}
	if err := publishAtomic(output, []byte("new contents\n")); err != nil {
		t.Fatal("atomic publication did not succeed")
	}
	if old, err := os.ReadFile(previous); err != nil || string(old) != "old contents\n" {
		t.Fatal("atomic publication wrote in place through the prior inode")
	}
	if got, err := os.ReadFile(output); err != nil || string(got) != "new contents\n" {
		t.Fatal("atomic publication did not replace the output byte for byte")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatal("atomic publication left a temporary file after success")
	}
}

func TestExecAtomicPublishRemovesFailedTemporary(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "directory")
	if err := os.Mkdir(output, 0o700); err != nil {
		t.Fatal("could not create the obstructed output path")
	}
	if err := publishAtomic(output, []byte("new contents\n")); err == nil {
		t.Fatal("atomic publication accepted a directory as its output file")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatal("atomic publication left a temporary file after rename failed")
	}
}

func execContractFunction(t *testing.T, path, name string) *ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal("could not parse runner source")
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return fn
		}
	}
	t.Fatal("runner source no longer has the contract function")
	return nil
}

func execContractCall(node ast.Node, name string) token.Pos {
	if call := execContractFirstCall(node, name); call != nil {
		return call.Pos()
	}
	return token.NoPos
}

func execContractFirstCall(node ast.Node, name string) *ast.CallExpr {
	var first *ast.CallExpr
	ast.Inspect(node, func(node ast.Node) bool {
		if first != nil {
			return false
		}
		if call, ok := node.(*ast.CallExpr); ok && execContractCallName(call) == name {
			first = call
			return false
		}
		return true
	})
	return first
}

func execContractCallName(call *ast.CallExpr) string {
	if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
		if receiver, ok := selector.X.(*ast.Ident); ok {
			return receiver.Name + "." + selector.Sel.Name
		}
		return selector.Sel.Name
	}
	if name, ok := call.Fun.(*ast.Ident); ok {
		return name.Name
	}
	return ""
}
