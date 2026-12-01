//go:build !windows

package main

import (
	"go/ast"
	"go/format"
	"go/token"
	"strings"
	"testing"
)

// Ordinary local files cannot reliably force Stat or ReadAll to fail after Open.
// Check that both errors reach the allocation refusal before their results are used.
func TestAllocationFileErrorsRefuseBeforeParsing(t *testing.T) {
	function := execContractFunction(t, "exec_allocation_unix.go", "readAllocation")
	for _, step := range []struct {
		call, guard, refusal string
	}{
		{"file.Stat", "err != nil || !info.Mode().IsRegular()", "allocation: must be a regular file"},
		{"io.ReadAll", "err != nil", "allocation: cannot read file"},
	} {
		t.Run(step.call, func(t *testing.T) {
			body := function.Body.List
			for i := 0; i+1 < len(body); i++ {
				assignment, ok := body[i].(*ast.AssignStmt)
				if !ok || len(assignment.Rhs) != 1 {
					continue
				}
				call, ok := assignment.Rhs[0].(*ast.CallExpr)
				if !ok || execContractCallName(call) != step.call {
					continue
				}
				guard, ok := body[i+1].(*ast.IfStmt)
				var condition strings.Builder
				if !ok || len(guard.Body.List) != 1 || format.Node(&condition, token.NewFileSet(), guard.Cond) != nil || condition.String() != step.guard {
					continue
				}
				if ret, ok := guard.Body.List[0].(*ast.ReturnStmt); ok &&
					execDelayHasNode(ret, &ast.ReturnStmt{}, `return nil, failf("`+step.refusal+`")`) {
					return
				}
			}
			t.Fatalf("%s failure must immediately return %q", step.call, step.refusal)
		})
	}
}

func TestAllocationStopsAfterDatabaseReplacement(t *testing.T) {
	// os.Environ supplies unique keys, so stopping here is an iteration
	// invariant and cannot be distinguished through a worker's environment.
	function := execContractFunction(t, "exec_allocation_unix.go", "allocationEnvironments")
	for node := range ast.Preorder(function.Body) {
		guard, ok := node.(*ast.IfStmt)
		if !ok || !execDelayHasNode(guard.Cond, &ast.CallExpr{}, `strings.HasPrefix(entry, runnerDatabaseEnv+"=")`) {
			continue
		}
		body := guard.Body.List
		if len(body) != 0 {
			if branch, ok := body[len(body)-1].(*ast.BranchStmt); ok && branch.Tok.String() == "break" {
				return
			}
		}
		t.Fatal("allocation environment scan must stop after replacing the database entry")
	}
	t.Fatal("allocation database environment match is missing")
}
