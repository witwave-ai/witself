package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/version"
)

const localUpdateTestUsage = "usage: witself local update apply --root=ABSOLUTE_PATH [--set-dir=DIRECTORY] [--json]\n" +
	"       witself local update discard --root=ABSOLUTE_PATH --confirm=discard-update [--json]\n"

func TestLocalUpdateUsage(t *testing.T) {
	const invalid = "local_update_arguments_invalid"
	const needsConfirm = "local_update_confirmation_required"
	const marker = "private-input-marker"
	root := "--root=" + filepath.Join(t.TempDir(), marker)
	set := "--set-dir=" + marker
	confirm := "--confirm=discard-update"
	cases := []struct {
		name, operation, reason string
		args                    []string
	}{
		{"bare", "unknown", invalid, nil},
		{"unknown_verb", "unknown", invalid, []string{marker, "apply", root}},
		{"namespace_help", "unknown", "", []string{"--help"}},
		{"apply_help", "apply", "", []string{"apply", "--help"}},
		{"discard_help", "discard", "", []string{"discard", "--help"}},
		{"unknown_flag", "apply", invalid, []string{"apply", root, "--" + marker}},
		{"extra_argument", "apply", invalid, []string{"apply", root, marker}},
		{"after_flag_terminator", "apply", invalid, []string{"apply", root, "--", marker}},
		{"missing_set_value", "apply", invalid, []string{"apply", root, "--set-dir"}},
		{"set_followed_by_flag", "apply", invalid, []string{"apply", root, "--set-dir", "--confirm=" + marker}},
		{"empty_set", "apply", invalid, []string{"apply", root, "--set-dir="}},
		{"repeated_set", "apply", invalid, []string{"apply", root, set, set}},
		{"set_with_discard", "discard", invalid, []string{"discard", root, confirm, set}},
		{"confirm_with_apply", "apply", invalid, []string{"apply", root, "--confirm=" + marker}},
		{"missing_apply_root", "apply", invalid, []string{"apply", set}},
		{"missing_discard_root", "discard", invalid, []string{"discard", confirm}},
		{"empty_root", "apply", invalid, []string{"apply", "--root="}},
		{"relative_apply_root", "apply", invalid, []string{"apply", "--root=" + marker}},
		{"relative_discard_root", "discard", invalid, []string{"discard", "--root=" + marker, confirm}},
		{"repeated_root", "apply", invalid, []string{"apply", root, root}},
		{"discard_unconfirmed", "discard", needsConfirm, []string{"discard", root}},
		{"missing_confirm_value", "discard", invalid, []string{"discard", root, "--confirm"}},
		{"empty_confirm", "discard", needsConfirm, []string{"discard", root, "--confirm="}},
		{"wrong_confirm", "discard", invalid, []string{"discard", root, "--confirm=" + marker}},
		{"short_confirm_value", "discard", invalid, []string{"discard", root, "--confirm=discard"}},
		{"wrong_case_confirm", "discard", invalid, []string{"discard", root, "--confirm=Discard-Update"}},
		{"padded_confirm", "discard", invalid, []string{"discard", root, confirm + " "}},
		{"short_confirm_flag", "discard", invalid, []string{"discard", root, "-c=discard-update"}},
		{"repeated_confirm", "discard", invalid, []string{"discard", root, confirm, confirm}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantCode, outcome, reason := 2, "refused", `,"reason":`+strconv.Quote(tc.reason)
			if tc.reason == "" {
				wantCode, outcome, reason = 0, "help", ""
			}
			for _, mode := range []string{"human", "json"} {
				t.Run(mode, func(t *testing.T) {
					args := tc.args
					wantOut, wantErr := "", localUpdateTestUsage
					if mode == "json" {
						args = append(slices.Clone(args), "--json")
						if slices.Contains(tc.args, "--") {
							args = append([]string{"--json"}, tc.args...)
						}
						wantOut = fmt.Sprintf("{\"operation\":%q,\"outcome\":%q%s,\"usage\":%q}\n", tc.operation, outcome, reason, localUpdateTestUsage)
						wantErr = ""
					}
					var stdout, stderr bytes.Buffer
					code := localUpdateCommand(args, func(localUpdateRequest, bool) int {
						t.Fatal("usage reached adapter")
						return 0
					}, &stdout, &stderr)
					if code != wantCode {
						t.Errorf("exit = %d, want %d", code, wantCode)
					}
					if strings.Contains(stdout.String()+stderr.String(), marker) {
						t.Fatal("usage reflected input")
					}
					if stdout.String() != wantOut || stderr.String() != wantErr {
						t.Fatal("usage output differs from the fixed receipt or text")
					}
				})
			}
		})
	}
}

func TestLocalUpdateRequests(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cell root")
	oldVersion := version.Version
	t.Cleanup(func() { version.Version = oldVersion })
	cases := []struct {
		name, build string
		args        []string
		want        localUpdateRequest
	}{
		{"start", "0.0.348", []string{"apply", "--root=" + root, "--set-dir=set directory"},
			localUpdateRequest{operation: "apply", root: root, setDir: "set directory", releaseTag: "v0.0.348", intent: "start"}},
		{"continue", "0.0.348", []string{"apply", "--root=" + root},
			localUpdateRequest{operation: "apply", root: root, releaseTag: "v0.0.348", intent: "continue"}},
		{"discard", "0.0.348", []string{"discard", "--root=" + root, "--confirm=discard-update"},
			localUpdateRequest{operation: "discard", root: root, confirm: "discard-update", releaseTag: "v0.0.348"}},
		{"development", "dev", []string{"apply", "--root", root, "--set-dir", "set directory"},
			localUpdateRequest{operation: "apply", root: root, setDir: "set directory", intent: "start"}},
		{"other_build_label", "0.0.348-SNAPSHOT", []string{"apply", "--root=" + root},
			localUpdateRequest{operation: "apply", root: root, releaseTag: "v0.0.348-SNAPSHOT", intent: "continue"}},
		{"literal_json_directory", "dev", []string{"apply", "--root=" + root, "--set-dir=--json"},
			localUpdateRequest{operation: "apply", root: root, setDir: "--json", intent: "start"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			version.Version = tc.build
			for _, mode := range []string{"human", "json"} {
				t.Run(mode, func(t *testing.T) {
					asJSON := mode == "json"
					args := tc.args
					if asJSON {
						args = append([]string{"--json"}, args...)
					}
					var stdout, stderr bytes.Buffer
					calls := 0
					code := localUpdateCommand(args, func(got localUpdateRequest, jsonOutput bool) int {
						calls++
						switch {
						case got.operation != tc.want.operation || got.root != tc.want.root:
							t.Error("adapter operation or root differs")
						case got.setDir != tc.want.setDir || got.confirm != tc.want.confirm:
							t.Error("adapter operand differs")
						case got.releaseTag != tc.want.releaseTag:
							t.Error("adapter release tag differs")
						case got.intent != tc.want.intent:
							t.Error("adapter intent differs")
						}
						if jsonOutput != asJSON {
							t.Error("adapter output mode differs")
						}
						return 7
					}, &stdout, &stderr)
					if calls != 1 || code != 7 || stdout.Len() != 0 || stderr.Len() != 0 {
						t.Fatal("command did not defer the accepted request to the adapter")
					}
				})
			}
		})
	}
}

func TestLocalUpdateReceiptWriteFailure(t *testing.T) {
	var stderr bytes.Buffer
	code := localUpdateCommand([]string{"--json"}, nil, liFull{}, &stderr)
	if code != 1 || stderr.String() != "local_update_output_failed\n" {
		t.Fatal("receipt write failure did not return the fixed diagnostic and exit 1")
	}
}

func TestLocalUpdateJSONDoesNotMoveOperands(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private-root-marker")
	var stdout, stderr bytes.Buffer
	code := localUpdateCommand([]string{"apply", "--root", "--json", root}, func(localUpdateRequest, bool) int {
		t.Fatal("misplaced root reached adapter")
		return 0
	}, &stdout, &stderr)
	want := fmt.Sprintf("{\"operation\":\"apply\",\"outcome\":\"refused\",\"reason\":\"local_update_arguments_invalid\",\"usage\":%q}\n", localUpdateTestUsage)
	if code != 2 || stdout.String() != want || stderr.Len() != 0 {
		t.Fatal("misplaced root did not return the fixed JSON usage refusal")
	}
}

func TestLocalUpdateDispatcherRemainsUnknown(t *testing.T) {
	stdout, stderr, code := capturePlanCLI(t, func() int { return localCmd([]string{"unknown-local-verb"}) })
	if code != 2 || stdout != "" || stderr == "" {
		t.Fatal("unknown local verb must give usage on stderr and exit 2")
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"bare", []string{"update"}},
		{"apply", []string{"update", "apply"}},
		{"discard", []string{"update", "discard"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotOut, gotErr, gotCode := capturePlanCLI(t, func() int { return localCmd(tc.args) })
			if gotOut != stdout || gotErr != stderr || gotCode != code {
				t.Fatal("update route differs from the shipped unknown-verb response")
			}
		})
	}
}

func TestLocalUpdateHasNoReferencesOutsideItsFiles(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || name == "local_update_command.go" || name == "local_update_command_test.go" {
			continue
		}
		file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		// Read every platform's files, including tests. The prefix is reserved
		// for the declarations that belong to the hidden update command.
		ast.Inspect(file, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && strings.HasPrefix(ident.Name, "localUpdate") {
				t.Errorf("%s references hidden update identifier %s", files.Position(ident.Pos()), ident.Name)
			}
			return true
		})
	}
}
