package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
	var partDefaults []string
	for _, line := range strings.Split(strings.ReplaceAll(string(makefile), "\r\n", "\n"), "\n") {
		if line == "STORE_TEST_WORKERS ?= $(if $(value WITSELF_TEST_DATABASE_URL),2,1)" {
			workerDefaults++
		}
		if strings.HasPrefix(line, "LOCALCELL_TEST_PARTS") {
			partDefaults = append(partDefaults, line)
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
		t.Fatal("STORE_TEST_WORKERS must default to 2 with a non-empty test database address and 1 otherwise")
	}
	if !slices.Equal(partDefaults, []string{"LOCALCELL_TEST_PARTS ?= 4"}) {
		t.Fatal("LOCALCELL_TEST_PARTS must default to CI's 4 parts, in one line")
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
	// The helper is asked before the number is compared, so it refuses a wrong number itself.
	const loop = `parts_args=; if [[ "$(LOCALCELL_TEST_PARTS)" != 1 ]]; then part=1; ` +
		`while bash scripts/ci-localcell-tests.sh "$$part" "$(LOCALCELL_TEST_PARTS)" >>"$$coverage_dir/localcell-parts" || exit $$?; ` +
		`[[ $$part != "$(LOCALCELL_TEST_PARTS)" ]]; do part=$$((part + 1)); done; parts_args=" -parts \"$$coverage_dir/localcell-parts\""; fi;`
	if strings.Count(recipe, loop) != 1 || strings.Index(recipe, loop) >= create {
		t.Fatal("CHECK_GO_RACE must list the parts of internal/localcell once, before it creates the allocation")
	}
	if !strings.Contains(command, ` -workers \"$(STORE_TEST_WORKERS)\"`) {
		t.Fatal("CHECK_GO_RACE must pass -workers to storetest")
	}
	if !strings.Contains(recipe, `if [[ -f $$coverage_dir/allocation ]]; then allocation_args=" -allocation \"$$coverage_dir/allocation\""; fi;`) ||
		!strings.HasSuffix(command, `$$allocation_args$$parts_args"`) {
		t.Fatal("CHECK_GO_RACE must pass -allocation when the file exists, and then the parts")
	}
	drop := strings.Index(recipe, `"$$coverage_dir/storealloc" drop -dir "$$coverage_dir"`)
	if drop < 0 || drop >= strings.Index(recipe, `rm -rf -- "$$coverage_dir"`) ||
		!strings.Contains(recipe, `trap finish EXIT; trap "interrupted INT" INT; trap "interrupted TERM" TERM; trap "interrupted HUP" HUP;`) ||
		!strings.Contains(recipe, `ended() { local i=0; while [[ -n $$! ]] && kill -0 "$$!" 2>/dev/null; do`) ||
		!strings.Contains(recipe, `release() { if [[ "$(STORE_TEST_WORKERS)" == 1 ]] || ended; then cleanup; return $$?; fi; printf "store-allocation: cleanup kept %s\n" "$$coverage_dir" >&2; return 1; };`) ||
		!strings.Contains(recipe, `trap "interruption=HUP" HUP; release || {`) ||
		!strings.Contains(recipe, `interrupted() { trap - EXIT; trap "" INT TERM HUP; release; reraise "$$1"; };`) {
		t.Fatal("CHECK_GO_RACE must drop the allocation after waiting and before removing the temporary directory")
	}
	if text, found := recipeBreaks(recipe); text != "" {
		t.Fatalf("%s (found %q)", text, found)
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

// TestStoreRunnerGateContractStatements feeds the contract's statements the line as it is, which they
// accept, and one text per evasion, each refused with the statement's own text: every form the third
// look at the allocator piece found the search before them accepted (STORE-TIME-2E-RC3), the forms it
// refused, a bare return, a third kill, a changed operand of each kill, and each listed word.
func TestStoreRunnerGateContractStatements(t *testing.T) {
	makefile, err := os.ReadFile(filepath.Join("..", "..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for _, candidate := range strings.Split(strings.ReplaceAll(string(makefile), "\r\n", "\n"), "\n") {
		if value, ok := strings.CutPrefix(candidate, "override CHECK_GO_RACE = "); ok {
			if line != "" {
				t.Fatal("CHECK_GO_RACE must be assigned once")
			}
			line = value
		}
	}
	const after = "exec bash -c 'coverage_dir=; " // Where a statement of its own is inserted.
	for _, row := range []struct {
		name     string
		old, new string // A replacement of old, which occurs once, by new; without old, new is inserted after after.
		want     string
	}{
		{name: "the line as it is"},

		{name: "bash -m", old: after, new: "exec bash -m -c 'coverage_dir=; ", want: recipeInvocation},
		{name: "bash -mc", old: after, new: "exec bash -mc 'coverage_dir=; ", want: recipeInvocation},
		{name: "bash -i", old: after, new: "exec bash -i -c 'coverage_dir=; ", want: recipeInvocation},
		{name: "bash -c -m", old: after, new: "exec bash -c -m 'coverage_dir=; ", want: recipeInvocation},
		{name: "bash -o monitor", old: after, new: "exec bash -o monitor -c 'coverage_dir=; ", want: recipeInvocation},
		{name: "sh instead of bash", old: after, new: "exec sh -c 'coverage_dir=; ", want: recipeInvocation},
		{name: "a nested bash -m", new: `bash -m -c "go version"; `, want: recipeInvocation},
		{name: "the ledger run by bash -m", old: "; bash scripts/check-store-ledger.sh ", new: "; bash -m scripts/check-store-ledger.sh ", want: recipeInvocation},
		{name: "the parts listed by bash -m", old: " while bash scripts/ci-localcell-tests.sh ", new: " while bash -m scripts/ci-localcell-tests.sh ", want: recipeInvocation},
		{name: "the parts listed by a second loop", new: " while bash scripts/ci-localcell-tests.sh 1 4; do exit 1; done; ", want: recipeInvocation},

		{name: "kill to the job's group", new: `kill -INT -"$$!"; `, want: recipeKills},
		{name: "kill -s to the job's group", new: `kill -s INT -- -"$$!"; `, want: recipeKills},
		{name: "kill to the shell's group by 0", new: `kill -TERM 0; `, want: recipeKills},
		{name: "kill after &&", new: `true && kill -INT -"$$!"; `, want: recipeKills},
		{name: "kill in a substitution", new: `x=$$(kill -INT -"$$!"); `, want: recipeKills},
		{name: "kill in a trap", new: `trap "kill -INT -- -$$!" USR1; `, want: recipeKills},
		{name: "kill to a computed group", new: `kill -INT $$((-$$!)); `, want: recipeKills},
		{name: "kill to a group held in a variable", new: `pg=-$$!; kill -INT "$$pg"; `, want: recipeKills},
		{name: "kill to the shell's own group", new: `kill -INT -- -$$$$; `, want: recipeKills},
		{name: "/bin/kill to the job's group", new: `/bin/kill -INT -- -"$$!"; `, want: recipeKills},
		{name: "a third kill -0", new: `kill -0 "$$!"; `, want: recipeKills},
		{name: "a third re-raise", new: `kill -s "$$1" "$$$$"; `, want: recipeKills},
		{name: "a third kill to the job alone", new: `kill -INT "$$!"; `, want: recipeKills},
		{name: "a third kill in the probe's own text", new: `true && kill -0 "$$!" 2>/dev/null; `, want: recipeKills},
		{name: "kill -0 to the job's group", old: `kill -0 "$$!" 2>/dev/null`, new: `kill -0 -"$$!" 2>/dev/null`, want: recipeKills},
		{name: "kill -0 to the shell's group", old: `kill -0 "$$!" 2>/dev/null`, new: `kill -0 0 2>/dev/null`, want: recipeKills},
		{name: "kill -0 by /bin/kill", old: `&& kill -0 "$$!"`, new: `&& /bin/kill -0 "$$!"`, want: recipeKills},
		{name: "the re-raise to the shell's group", old: `kill -s "$$1" "$$$$"`, new: `kill -s "$$1" -- -"$$$$"`, want: recipeKills},
		{name: "the re-raise to the job", old: `kill -s "$$1" "$$$$"`, new: `kill -s "$$1" "$$!"`, want: recipeKills},
		{name: "the re-raise removed", old: `kill -s "$$1" "$$$$"; `, new: "", want: recipeKills},

		{name: "set -m", new: "set -m; ", want: recipeNone},
		{name: "set +m", new: "set +m; ", want: recipeNone},
		{name: "set -bm", new: "set -bm; ", want: recipeNone},
		{name: "set -mb", new: "set -mb; ", want: recipeNone},
		{name: "set -B -m", new: "set -B -m; ", want: recipeNone},
		{name: "set -e -m", new: "set -e -m; ", want: recipeNone},
		{name: "set +B -m", new: "set +B -m; ", want: recipeNone},
		{name: "set -o monitor", new: "set -o monitor; ", want: recipeNone},
		{name: "set -e", new: "set -e; ", want: recipeNone},
		{name: "shopt", new: "shopt -s checkjobs; ", want: recipeNone},
		{name: "setsid", new: "setsid true; ", want: recipeNone},
		{name: "pkill -g", new: `pkill -INT -g "$$$$"; `, want: recipeNone},
		{name: "killall -g", new: "killall -INT -g go; ", want: recipeNone},
		{name: "killpg", new: `killpg INT "$$!"; `, want: recipeNone},
		{name: "jobs", new: "jobs -p; ", want: recipeNone},
		{name: "fg", new: "fg; ", want: recipeNone},
		{name: "bg", new: "bg; ", want: recipeNone},
		{name: "disown", new: "disown -a; ", want: recipeNone},
		{name: "nohup", new: "nohup true; ", want: recipeNone},
		{name: "monitor", new: "SHELLOPTS=monitor; ", want: recipeNone},

		{name: "release's bare return", old: "then cleanup; return $$?; fi;", new: "then cleanup; return; fi;", want: recipeStatuses},
		{name: "a bare return before a brace", old: "return 0; }; ended()", new: "return; }; ended()", want: recipeStatuses},
		{name: "a return of a variable", old: "then cleanup; return $$?; fi;", new: "then cleanup; return $$status; fi;", want: recipeStatuses},
		{name: "a bare exit", old: `exit "$$status"; }`, new: "exit; }", want: recipeStatuses},
		{name: "a bare return of its own", new: "return; ", want: recipeStatuses},
		{name: "reraise ends with its kill", old: `kill -s "$$1" "$$$$"; exit 1; }`, new: `kill -s "$$1" "$$$$"; }`, want: recipeStatuses},
		{name: "release ends with cleanup", old: `"$$coverage_dir" >&2; return 1; }; reraise()`, new: `"$$coverage_dir" >&2; cleanup; }; reraise()`, want: recipeStatuses},
	} {
		t.Run(row.name, func(t *testing.T) {
			recipe := line
			switch {
			case row.old != "":
				if strings.Count(recipe, row.old) != 1 {
					t.Fatalf("the row's text %q must occur once in the line", row.old)
				}
				recipe = strings.Replace(recipe, row.old, row.new, 1)
			case row.new != "":
				recipe = strings.Replace(recipe, after, after+row.new, 1)
			}
			if recipe == line && row.name != "the line as it is" {
				t.Fatal("the row must change the line")
			}
			text, found := recipeBreaks(recipe)
			if text != row.want {
				t.Fatalf("got %q (found %q), want %q", text, found, row.want)
			}
			if row.want != "" && found == "" {
				t.Fatal("a refusal must name what it found")
			}
			t.Logf("%s (found %q)", text, found)
		})
	}
}

// The statements of what the gate's recipe holds (ruling T110), each with its own fatal text: a list
// of what the line may hold, not a search for what it may not. The test job stays in the recipe
// shell's process group, where a terminal's and a group's signals reach it (STORE-TIME-2E-RC2), and
// no status is left to a bare return or exit, which in a function run by a trap takes the status of
// the last command before the trap (STORE-TIME-2E-RC3).
const (
	recipeInvocation = "CHECK_GO_RACE must be run by exec bash -c with no other option, and run bash otherwise only as bash scripts/check-store-ledger.sh and while bash scripts/ci-localcell-tests.sh, each once"
	recipeKills      = `CHECK_GO_RACE must hold exactly two kill commands: the test of the job, kill -0 "$$!" 2>/dev/null, and the re-raise on the shell's own process, kill -s "$$1" "$$$$"`
	recipeNone       = "CHECK_GO_RACE must hold none of set with an option, shopt, setsid, pkill, killall, killpg, jobs, fg, bg, disown, nohup or monitor"
	recipeStatuses   = `CHECK_GO_RACE must give every return and exit an explicit status (return 0, return 1, return $$?, exit 1, exit $$? or exit "$$status") and end every function with one or with reraise`
)

var (
	recipeBash      = regexp.MustCompile(`\bbash\b`)
	recipeKill      = regexp.MustCompile(`\bkill\b`)
	recipeForbidden = regexp.MustCompile(`\bset\s+[-+]|\b(?:shopt|setsid|pkill|killall|killpg|jobs|fg|bg|disown|nohup|monitor)\b`)
	recipeStatus    = regexp.MustCompile(`\b(?:return|exit)\b`)
	recipeFunction  = regexp.MustCompile(`\b\w+\(\) \{ `)
	recipeEnd       = regexp.MustCompile(`(?:return (?:0|1|\$\$\?)|exit (?:1|\$\$\?|"\$\$status")|reraise "\$\$\w+"); $`)
)

// recipeBreaks returns the fatal text of the first of the statements above that a recipe breaks, in
// their order, with the command that breaks it; "" and "" when it holds them all.
//
// It reads the line's text, before the shell removes quotes and expands words, so it is no boundary:
// a word hidden from the text (an empty quote inside it, eval, an expansion) passes it. Its job is to
// refuse the plain forms an honest edit would write, with a sentence that says why. What the line
// does is held by the gate's own script test, whose rows fail when the test job leaves the recipe
// shell's process group however that is spelled, and its bytes by the line's two literal copies.
func recipeBreaks(recipe string) (text, found string) {
	const run, ledger = "exec bash -c '", "; bash scripts/check-store-ledger.sh "
	const parts = " while bash scripts/ci-localcell-tests.sh "
	if !strings.HasPrefix(recipe, run) {
		return recipeInvocation, statement(recipe, 0)
	}
	bashes := recipeBash.FindAllStringIndex(recipe, -1)
	for _, at := range bashes {
		if at[0] != len("exec ") && !strings.HasPrefix(recipe[max(at[0]-2, 0):], ledger) &&
			!strings.HasPrefix(recipe[max(at[0]-len(" while "), 0):], parts) {
			return recipeInvocation, statement(recipe, at[0])
		}
	}
	if len(bashes) != 3 || strings.Count(recipe, ledger) != 1 || strings.Count(recipe, parts) != 1 {
		return recipeInvocation, fmt.Sprintf("bash %d times", len(bashes))
	}

	const probe, reraise = `&& kill -0 "$$!" 2>/dev/null;`, `; kill -s "$$1" "$$$$";`
	kills := recipeKill.FindAllStringIndex(recipe, -1)
	for _, at := range kills {
		if !strings.HasPrefix(recipe[max(at[0]-3, 0):], probe) && !strings.HasPrefix(recipe[max(at[0]-2, 0):], reraise) {
			return recipeKills, statement(recipe, at[0])
		}
	}
	if len(kills) != 2 || strings.Count(recipe, probe) != 1 || strings.Count(recipe, reraise) != 1 {
		return recipeKills, fmt.Sprintf("kill %d times", len(kills))
	}

	if at := recipeForbidden.FindStringIndex(recipe); at != nil {
		return recipeNone, statement(recipe, at[0])
	}

	for _, at := range recipeStatus.FindAllStringIndex(recipe, -1) {
		explicit := false
		for _, form := range []string{"return 0;", "return 1;", "return $$?;", "exit 1;", "exit $$?;", `exit "$$status";`} {
			explicit = explicit || strings.HasPrefix(recipe[at[0]:], form)
		}
		if !explicit {
			return recipeStatuses, statement(recipe, at[0])
		}
	}
	for _, at := range recipeFunction.FindAllStringIndex(recipe, -1) {
		depth, end := 0, -1
		for i := at[1] - 2; i < len(recipe) && end < 0; i++ {
			switch recipe[i] {
			case '{':
				depth++
			case '}':
				if depth--; depth == 0 {
					end = i
				}
			}
		}
		if end < 0 {
			return recipeStatuses, statement(recipe, at[0])
		}
		if body := recipe[at[1]:end]; !recipeEnd.MatchString(body) {
			body = strings.TrimSuffix(strings.TrimSpace(body), ";")
			if last := strings.LastIndex(body, "; "); last >= 0 {
				body = body[last+2:]
			}
			return recipeStatuses, recipe[at[0]:at[1]-3] + " ends with " + body
		}
	}
	return "", ""
}

// statement returns the command of a recipe that starts at an index, up to the next ";".
func statement(recipe string, at int) string {
	command, _, _ := strings.Cut(recipe[at:], ";")
	if len(command) > 72 {
		command = command[:72] + "…"
	}
	return command
}
