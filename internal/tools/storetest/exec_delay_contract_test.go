//go:build !windows

package main

import (
	"go/ast"
	"go/format"
	"go/token"
	"strings"
	"testing"
	"time"
)

func TestExecDelayMatchesGoTest(t *testing.T) {
	const fatal = "runner delay diverged from cmd/go or the one-minute default"
	// cmd/go sets testWaitDelay = max(5s, timeout/10) and
	// testKillTimeout = timeout + max(1m, testWaitDelay) for positive
	// timeouts. With zero timeout, shutdown and converter waits use 1m.
	for _, row := range []struct{ timeout, want time.Duration }{
		{0, time.Minute},
		{time.Second, 5 * time.Second},
		{49 * time.Second, 5 * time.Second},
		{50 * time.Second, 5 * time.Second},
		{51 * time.Second, 5100 * time.Millisecond},
		{10 * time.Minute, time.Minute},
		{30 * time.Minute, 3 * time.Minute},
		{60 * time.Minute, 6 * time.Minute},
	} {
		fromGo := time.Minute
		if row.timeout > 0 {
			fromGo = max(5*time.Second, row.timeout/10)
		}
		if got := testDelay(row.timeout); got != row.want || got != fromGo {
			t.Logf("timeout %v: got %v, want %v, cmd/go calculation %v", row.timeout, got, row.want, fromGo)
			t.Fatal(fatal)
		}
	}
}

func TestExecChildDelayWiring(t *testing.T) {
	const fatal = "subprocess output waits did not use the parsed test delay"
	entry := execContractFunction(t, "exec_unix.go", "runRouted")
	if !execDelayHasNode(entry.Body, &ast.CallExpr{}, "interruptionContext(testDelay(flags.Timeout))") ||
		!execDelayHasCall(t, "exec_process_unix.go", "refresh", "out.reader.SetReadDeadline(limit)") ||
		!execDelayHasCall(t, "exec_process_unix.go", "copy", "child.writing(true)") ||
		!execDelayHasCall(t, "exec_process_unix.go", "copy", "child.writing(false)") ||
		!execDelayHasCall(t, "exec_process_unix.go", "writing", "p.refresh()") ||
		!execDelayHasCall(t, "exec_process_unix.go", "wait", "p.refresh()") {
		t.Fatal(fatal)
	}
	for _, row := range []struct{ file, function, call string }{
		{"exec_unix.go", "listTests", "child.wait(r.deadline, r.captureSilence())"},
		{"exec_unix.go", "denominator", "child.wait(r.deadline, r.captureSilence())"},
		{"exec_worker_unix.go", "executeWorker", "child.wait(time.Time{}, r.captureSilence())"},
		{"exec_worker_unix.go", "runWorker", "converter.wait(time.Now().Add(r.delay), r.delay)"},
	} {
		if !execDelayHasCall(t, row.file, row.function, row.call) {
			t.Log(row.function)
			t.Fatal(fatal)
		}
	}
}

func TestExecConverterWriteDelayWiring(t *testing.T) {
	init := execContractFunction(t, "exec_worker_unix.go", "runWorker")
	if !execDelayHasNode(init.Body, &ast.KeyValueExpr{}, "delay: r.delay") ||
		!execDelayHasCall(t, "exec_stream_unix.go", "convert", "w.converter.SetWriteDeadline(time.Now().Add(w.delay))") {
		t.Fatal("converter write did not use the parsed test delay")
	}
}

func TestExecConverterCompletionDelayWiring(t *testing.T) {
	if !execDelayHasCall(t, "exec_worker_unix.go", "runWorker", "converter.wait(time.Now().Add(r.delay), r.delay)") {
		t.Fatal("converter completion did not use the parsed test delay")
	}
}

func TestExecWorkerHasNoRunnerWatchdog(t *testing.T) {
	if !execDelayHasCall(t, "exec_worker_unix.go", "executeWorker", "child.wait(time.Time{}, r.captureSilence())") {
		t.Fatal("runner installed a watchdog on the worker")
	}
}

func TestExecPreflightKeepsRunnerDeadlines(t *testing.T) {
	if !execDelayHasCall(t, "exec_unix.go", "listTests", "child.wait(r.deadline, r.captureSilence())") ||
		!execDelayHasCall(t, "exec_unix.go", "denominator", "child.wait(r.deadline, r.captureSilence())") {
		t.Fatal("runner removed a preflight deadline")
	}
}

func execDelayHasCall(t *testing.T, file, function, call string) bool {
	t.Helper()
	body := execContractFunction(t, file, function).Body
	return execDelayHasNode(body, &ast.CallExpr{}, call)
}

func execDelayHasNode[Node ast.Node](root ast.Node, _ Node, want string) bool {
	found := false
	ast.Inspect(root, func(node ast.Node) bool {
		if match, ok := node.(Node); ok {
			var source strings.Builder
			found = found || (format.Node(&source, token.NewFileSet(), match) == nil && source.String() == want)
		}
		return !found
	})
	return found
}
