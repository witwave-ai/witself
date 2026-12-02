package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestStoreRunnerGateContract(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}

	const assignment = "override CHECK_GO_RACE = "
	var recipe string
	var assignments int
	var workerDefaults int
	for _, line := range strings.Split(strings.ReplaceAll(string(makefile), "\r\n", "\n"), "\n") {
		if line == "STORE_TEST_WORKERS ?= 1" {
			workerDefaults++
		}
		if value, ok := strings.CutPrefix(line, assignment); ok {
			recipe = value
			assignments++
		}
	}
	if assignments != 1 || strings.Count(recipe, "go test ./...") != 1 {
		t.Fatal("CHECK_GO_RACE must contain exactly one root go test")
	}
	if workerDefaults != 1 {
		t.Fatal("STORE_TEST_WORKERS must default to 1")
	}
	_, command, _ := strings.Cut(recipe, "exec go test ./...")
	command, _, _ = strings.Cut(command, ";")
	if !strings.HasPrefix(command, ` -race -shuffle=on -timeout=$(STORE_TEST_TIMEOUT) -covermode=atomic -coverprofile="$$coverage_dir/coverage.out"`) {
		t.Fatal("CHECK_GO_RACE must retain the root race, shuffle, timeout and coverage flags")
	}
	if !strings.Contains(recipe, `go build -o "$$coverage_dir/storetest" ./internal/tools/storetest`) ||
		!strings.Contains(command, ` -exec "\"$$coverage_dir/storetest\"`) {
		t.Fatal("CHECK_GO_RACE must build and run storetest with -exec")
	}
	if !strings.Contains(recipe, `converter=$$(go tool -n test2json`) ||
		!strings.Contains(command, ` -converter \"$$converter\"`) {
		t.Fatal("CHECK_GO_RACE must resolve and pass -converter")
	}
	build := strings.Index(recipe, `go build -o "$$coverage_dir/storealloc" ./internal/tools/storealloc`)
	if build < 0 {
		t.Fatal("CHECK_GO_RACE must build storealloc in the temporary directory")
	}
	create := strings.Index(recipe, `"$$coverage_dir/storealloc" create -dir "$$coverage_dir" -workers "$(STORE_TEST_WORKERS)" || exit $$?;`)
	if create <= build || create >= strings.Index(recipe, "exec go test") {
		t.Fatal("CHECK_GO_RACE must create the allocation before go test")
	}
	if !strings.Contains(command, ` -workers \"$(STORE_TEST_WORKERS)\"`) {
		t.Fatal("CHECK_GO_RACE must pass -workers to storetest")
	}
	if !strings.Contains(recipe, `if [[ -f $$coverage_dir/allocation ]]; then allocation_args=" -allocation \"$$coverage_dir/allocation\""; fi;`) ||
		!strings.HasSuffix(command, `$$allocation_args"`) {
		t.Fatal("CHECK_GO_RACE must pass -allocation when the file exists")
	}
	drop := strings.Index(recipe, `"$$coverage_dir/storealloc" drop -dir "$$coverage_dir"`)
	if drop < 0 || drop >= strings.Index(recipe, `rm -rf -- "$$coverage_dir"`) ||
		!strings.Contains(recipe, `trap finish EXIT; trap "interrupted INT" INT; trap "interrupted TERM" TERM; trap "interrupted HUP" HUP;`) ||
		!strings.Contains(recipe, `ended() { local i=0; while [[ -n $$! ]] && kill -0 "$$!" 2>/dev/null; do`) ||
		!strings.Contains(recipe, `release() { if [[ "$(STORE_TEST_WORKERS)" == 1 ]] || ended; then cleanup; return; fi;`) ||
		!strings.Contains(recipe, `trap "interruption=HUP" HUP; release || {`) ||
		!strings.Contains(recipe, `interrupted() { trap - EXIT; trap "" INT TERM HUP; release; reraise "$$1"; };`) {
		t.Fatal("CHECK_GO_RACE must drop the allocation after waiting and before removing the temporary directory")
	}
	if use := jobControl(recipe); use != "" {
		t.Fatalf("CHECK_GO_RACE must keep the test job in the recipe shell's process group, without job control or a signal to a process group (found %q)", use)
	}
	if !strings.Contains(recipe, `export WITSELF_STORE_TEST_LEDGER="$$coverage_dir/store-ledger.txt"; exec go test`) {
		t.Fatal("CHECK_GO_RACE must set WITSELF_STORE_TEST_LEDGER for go test")
	}
	if !strings.HasSuffix(recipe, `wait "$$!" || exit $$?; bash scripts/check-store-ledger.sh "$$coverage_dir/store-ledger.txt"'`) {
		t.Fatal("CHECK_GO_RACE must check the ledger after go test succeeds")
	}

	list := exec.Command("go", "list", "./internal/store/...")
	list.Dir = root
	output, err := list.Output()
	if err != nil {
		t.Fatalf("go list ./internal/store/... failed: %v", err)
	}
	packages := strings.Fields(string(output))
	if len(packages) != 1 || packages[0] != "github.com/witwave-ai/witself/internal/store" {
		t.Fatalf("go list ./internal/store/... must return only the routed store package (got %d packages)", len(packages))
	}
}

// jobControl returns the first use in a recipe of job control (set -m or +m, alone or in a
// cluster of options, the monitor option, setsid) or of a kill whose target is a process
// group (an operand that begins with "-", or 0), and "" when there is none. A test job in a
// group of its own no longer receives a terminal's or a group's signals (STORE-TIME-2E-RC2).
func jobControl(recipe string) string {
	if use := regexp.MustCompile(`\bset\s+[-+][A-Za-z]*m\b|\bmonitor\b|\bsetsid\b|\bkillpg\b`).FindString(recipe); use != "" {
		return use
	}
	for _, at := range regexp.MustCompile(`\bkill\b`).FindAllStringIndex(recipe, -1) {
		command := recipe[at[0]:]
		if end := strings.IndexAny(command, ";&|)}\n"); end >= 0 {
			command = command[:end]
		}
		fields := strings.Fields(command)[1:]
		unquote := func(i int) string { return strings.Trim(fields[i], `"'`) }
		i := 0
		if i < len(fields) && (unquote(i) == "-s" || unquote(i) == "-n") {
			i += 2
		} else if i < len(fields) && strings.HasPrefix(unquote(i), "-") && unquote(i) != "--" {
			i++
		}
		if i < len(fields) && unquote(i) == "--" {
			i++
		}
		for ; i < len(fields); i++ {
			if operand := unquote(i); strings.HasPrefix(operand, "-") || operand == "0" {
				return command
			}
		}
	}
	return ""
}
