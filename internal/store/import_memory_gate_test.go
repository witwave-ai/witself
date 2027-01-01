package store

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestImportPeakMemoryGateIsWired(t *testing.T) {
	makefile, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(makefile), "\r\n", "\n")
	check := checkRecipe(text, "check")
	// check runs its Go phase in place, or through scripts/check-gate.py as the
	// private check-go-phase beside check-infra, as make chooses where it expands
	// the recipe. Either way the peak test is next; check holds no conditional.
	const goPhase = "\t+$(if $(CHECK_GATE_SERIAL),$(CHECK_GO_STREAM),python3 scripts/check-gate.py \"$(MAKE)\" check-go-phase check-infra)\n" +
		"\t$(if $(CHECK_GATE_SERIAL),$(CHECK_GO_RACE))\n"
	const peak = "\tWITSELF_TEST_REQUIRE_PEAK_MEMORY=1 go test ./internal/store -run '^TestImportPeakMemory$$' -count=1 -v -timeout=15m\n"
	directives := regexp.MustCompile(`(?m)^[^\t\n#].*$`).FindAllString(check, -1)
	if len(directives) != 1 || !strings.Contains(check, goPhase+peak) {
		t.Fatal("Makefile check must run the required no-race peak test immediately after its race suite")
	}
	// What the Go phase runs: every line naming one of its variables, and every
	// assignment line naming the race's timeout. A further assignment in any form,
	// or a changed command, changes these lines.
	race := `override CHECK_GO_RACE = exec bash -c 'coverage_dir=; ` +
		`cleanup() { if [[ -z $$coverage_dir ]]; then return 0; fi; ` +
		`if [[ -x $$coverage_dir/storealloc ]] && ! (trap "" INT TERM HUP; exec "$$coverage_dir/storealloc" drop -dir "$$coverage_dir"); then printf "store-allocation: cleanup kept %s\n" "$$coverage_dir" >&2; return 1; fi; rm -rf -- "$$coverage_dir"; return 0; }; ` +
		`ended() { local i=0; while [[ -n $$! ]] && kill -0 "$$!" 2>/dev/null; do if [[ $$i -ge 50 ]]; then return 1; fi; sleep 0.1; i=$$((i + 1)); done; return 0; }; ` +
		`release() { if [[ "$(STORE_TEST_WORKERS)" == 1 ]] || ended; then cleanup; return $$?; fi; printf "store-allocation: cleanup kept %s\n" "$$coverage_dir" >&2; return 1; }; ` +
		`reraise() { trap - "$$1"; kill -s "$$1" "$$$$"; exit 1; }; ` +
		`finish() { status=$$?; trap - EXIT; interruption=; trap "interruption=INT" INT; trap "interruption=TERM" TERM; trap "interruption=HUP" HUP; release || { if [[ $$status -eq 0 ]]; then status=1; fi; }; if [[ -n $$interruption ]]; then reraise "$$interruption"; fi; exit "$$status"; }; ` +
		`interrupted() { trap - EXIT; trap "" INT TERM HUP; release; reraise "$$1"; }; ` +
		`trap finish EXIT; trap "interrupted INT" INT; trap "interrupted TERM" TERM; trap "interrupted HUP" HUP; ` +
		`coverage_dir=$$(mktemp -d /tmp/witself-check-go.XXXXXX) || exit $$?; ` +
		`{ trap - INT QUIT; go build -o "$$coverage_dir/storetest" ./internal/tools/storetest >/dev/null 2>&1 || { printf "%s\n" "store-runner: FAIL build failed" >&2; exit 1; }; ` +
		`go build -o "$$coverage_dir/storealloc" ./internal/tools/storealloc >/dev/null 2>&1 || { printf "%s\n" "store-allocation: FAIL build failed" >&2; exit 1; }; ` +
		`converter=$$(go tool -n test2json 2>/dev/null); ` +
		`if [[ $$? -ne 0 || $$converter != /* || ! -f $$converter || ! -x $$converter ]]; then printf "%s\n" "store-runner: FAIL test2json resolution failed" >&2; exit 1; fi; ` +
		`parts_args=; if [[ "$(LOCALCELL_TEST_PARTS)" != 1 ]]; then part=1; while bash scripts/ci-localcell-tests.sh "$$part" "$(LOCALCELL_TEST_PARTS)" >>"$$coverage_dir/localcell-parts" || exit $$?; [[ $$part != "$(LOCALCELL_TEST_PARTS)" ]]; do part=$$((part + 1)); done; parts_args=" -parts \"$$coverage_dir/localcell-parts\""; fi; ` +
		`"$$coverage_dir/storealloc" create -dir "$$coverage_dir" -workers "$(STORE_TEST_WORKERS)" || exit $$?; ` +
		`allocation_args=; if [[ -f $$coverage_dir/allocation ]]; then allocation_args=" -allocation \"$$coverage_dir/allocation\""; fi; ` +
		`export WITSELF_STORE_TEST_LEDGER="$$coverage_dir/store-ledger.txt"; ` +
		`exec go test ./... -race -shuffle=on -timeout=$(STORE_TEST_TIMEOUT) -covermode=atomic -coverprofile="$$coverage_dir/coverage.out" ` +
		`-exec "\"$$coverage_dir/storetest\" -converter \"$$converter\" -workers \"$(STORE_TEST_WORKERS)\"$$allocation_args$$parts_args"; } <&0 & wait "$$!" || exit $$?; ` +
		`bash scripts/check-store-ledger.sh "$$coverage_dir/store-ledger.txt"'`
	want := append([]string{"override CHECK_GO_STREAM = $(MAKE) check-localcell-stream", race},
		strings.Split(goPhase+"\t+$(CHECK_GO_STREAM)\n\t$(CHECK_GO_RACE)", "\n")...)
	named := regexp.MustCompile(`(?m)^.*CHECK_GO_.*$`).FindAllString(text, -1)
	timeouts := regexp.MustCompile(`(?m)^[^\t#\n]*STORE_TEST_TIMEOUT.*$`).FindAllString(text, -1)
	if strings.Join(named, "\n") != strings.Join(want, "\n") || len(timeouts) != 2 || timeouts[1] != race ||
		!regexp.MustCompile(`^STORE_TEST_TIMEOUT \?= [0-9][0-9.hms]*$`).MatchString(timeouts[0]) ||
		checkRecipe(text, "check-go-phase") != "check-go-phase:\n\t+$(CHECK_GO_STREAM)\n\t$(CHECK_GO_RACE)\n" {
		t.Fatal("Makefile Go phase must be assigned once and run exactly as check and check-go-phase name it")
	}
	const storeStep = "      - name: test store\n"
	const peakStep = "      - name: test import peak memory (no race)\n" +
		"        env:\n" +
		"          WITSELF_TEST_REQUIRE_PEAK_MEMORY: \"1\"\n" +
		"        run: go test ./internal/store -run '^TestImportPeakMemory$' -count=1 -v -timeout=15m\n"
	for _, name := range []string{"ci.yml", "release.yml"} {
		t.Run(name, func(t *testing.T) {
			workflow, err := os.ReadFile("../../.github/workflows/" + name)
			if err != nil {
				t.Fatal(err)
			}
			job := regexp.MustCompile(`(?m)^  go-store:\n((?:    [^\n]*\n|\n)*)`).FindString(string(workflow))
			before, after := strings.Index(job, storeStep), strings.Index(job, peakStep)
			if before < 0 || after <= before {
				t.Fatal("go-store must run the required no-race peak step after test store")
			}
		})
	}
}

// checkRecipe returns a target's rule line and recipe, with the conditional
// lines make reads inside the recipe and without trailing blank lines.
func checkRecipe(makefile, name string) string {
	rule := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + `:[^\n]*\n(?:\t[^\n]*\n|\n|(?:ifn?eq|else|endif)\b[^\n]*\n)*`)
	return strings.TrimRight(rule.FindString(makefile), "\n") + "\n"
}
