//go:build !windows

package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecFanoutLaunchBudget(t *testing.T) {
	control, stop := interruptionContext(time.Second)
	t.Cleanup(func() {
		stop()
		control.stopTimer()
	})
	path := filepath.Join(t.TempDir(), "launched")
	worker := workerLocation{"parallel", 1}
	run := routedRun{runControl: control, workers: 2, deadline: time.Now().Add(-time.Second)}
	command := func() *exec.Cmd {
		return exec.Command("/bin/sh", "-c", `printf '%s' "$1" > "$2"`, "worker", "-test.timeout=1h", path)
	}
	_, _, err := run.executeWorker(worker, command(), &workerOutput{})
	const want = "store-runner: FAIL deadline exhausted before worker parallel/1 started"
	if err == nil || err.Error() != want {
		t.Fatalf("expired worker launch: got %v, want %q", err, want)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("expired worker reached its test binary")
	}
	const budget = 3 * time.Second
	run.deadline = time.Now().Add(budget)
	result, _, err := run.executeWorker(worker, command(), &workerOutput{})
	if err != nil || result.status != 0 {
		t.Fatalf("in-budget worker launch: exit=%d, error=%v", result.status, err)
	}
	data := readProcessFile(t, path, "in-budget worker did not launch")
	remaining, parseErr := time.ParseDuration(strings.TrimPrefix(string(data), "-test.timeout="))
	if parseErr != nil || remaining <= 0 || remaining > budget {
		t.Fatalf("worker launch timeout=%q, want a positive duration within %s", data, budget)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	control.cancel(context.Canceled)
	_, _, err = run.executeWorker(worker, command(), &workerOutput{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled worker launch: got %v, want context canceled", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("canceled worker reached its test binary")
	}
}

func TestExecFanoutPlansOnce(t *testing.T) {
	var calls int
	for _, path := range []string{"exec_unix.go", "exec_fanout_unix.go"} {
		source, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(source, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "plan" {
					calls++
				}
			}
			return true
		})
	}
	if calls != 1 {
		t.Fatalf("runner plan calls=%d, want 1", calls)
	}
}
