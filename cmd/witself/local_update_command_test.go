package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/version"
)

const localUpdateTestUsage = "usage: witself local update apply --root=PATH --set=DIR\n" +
	"       witself local update apply --root=PATH\n" +
	"       witself local update discard --root=PATH --operation=ID --confirm=discard-pending-update\n" +
	"Updates the installation at PATH, not this program. PATH and DIR are absolute.\n" +
	"apply with --set starts an update to this program's own release, from the component set in DIR.\n" +
	"apply without --set continues the update that is pending. While one is pending, --set starts no other.\n" +
	"discard gives up the held update ID. The installed release stays.\n"

const localUpdateTestID = "update_abcdefghijklmnop"

func TestLocalUpdateUsage(t *testing.T) {
	parent, root := lcaRoot(t)
	dir := filepath.Join(parent, "component set")
	before := lcaTree(t, parent)

	rootArg := "--root=" + root
	setArg := "--set=" + dir
	operationArg := "--operation=" + localUpdateTestID
	confirmArg := "--confirm=discard-pending-update"
	start := []string{"apply", rootArg, setArg}
	continuing := []string{"apply", rootArg}
	discard := []string{"discard", rootArg, operationArg, confirmArg}
	noApplyRoot := continuing[:1]
	noDiscardRoot := slices.Concat(discard[:1], discard[2:])
	noDiscardOperation := slices.Concat(discard[:2], discard[3:])
	noDiscardConfirm := discard[:3]
	withWord := func(args []string, word string) []string {
		return slices.Concat(args, []string{word})
	}
	for _, tc := range []struct {
		name string
		args []string
		help bool
	}{
		{"bare", nil, false},
		{"missing_verb", continuing[1:], false},
		{"unknown_verb", withWord([]string{"recover"}, rootArg), false},
		{"uppercase_verb", withWord([]string{"Apply"}, rootArg), false},
		{"extra_argument", withWord(continuing, "private-extra-word"), false},
		{"json_flag", withWord(continuing, "--json"), false},
		{"set_dir_flag", withWord(continuing, "--set-dir="+dir), false},
		{"release_tag_flag", withWord(continuing, "--release-tag=v0.0.348"), false},
		{"missing_set_value", withWord(continuing, "--set"), false},
		{"set_with_discard", withWord(discard, setArg), false},
		{"operation_with_apply", withWord(continuing, operationArg), false},
		{"confirm_with_apply", withWord(continuing, confirmArg), false},
		{"repeated_root", withWord(continuing, rootArg), false},
		{"repeated_set", withWord(start, setArg), false},
		{"repeated_operation", withWord(discard, operationArg), false},
		{"repeated_confirm", withWord(discard, confirmArg), false},
		{"missing_apply_root", noApplyRoot, false},
		{"empty_apply_root", withWord(noApplyRoot, "--root="), false},
		{"relative_apply_root", withWord(noApplyRoot, "--root=relative-root"), false},
		{"spaced_apply_root", withWord(noApplyRoot, "--root= "+root), false},
		{"missing_discard_root", noDiscardRoot, false},
		{"empty_discard_root", withWord(noDiscardRoot, "--root="), false},
		{"relative_discard_root", withWord(noDiscardRoot, "--root=relative-root"), false},
		{"spaced_discard_root", withWord(noDiscardRoot, "--root= "+root), false},
		{"empty_set", withWord(continuing, "--set="), false},
		{"relative_set", withWord(continuing, "--set=relative-set"), false},
		{"spaced_set", withWord(continuing, "--set= "+dir), false},
		{"missing_operation", noDiscardOperation, false},
		{"empty_operation", withWord(noDiscardOperation, "--operation="), false},
		{"missing_confirm", noDiscardConfirm, false},
		{"empty_confirm", withWord(noDiscardConfirm, "--confirm="), false},
		{"old_confirm", withWord(noDiscardConfirm, "--confirm=discard-update"), false},
		{"short_confirm", withWord(noDiscardConfirm, "--confirm=discard-pending"), false},
		{"uppercase_confirm", withWord(noDiscardConfirm, "--confirm=Discard-pending-update"), false},
		{"spaced_confirm", withWord(noDiscardConfirm, confirmArg+" "), false},
		{"namespace_help", []string{"--help"}, true},
		{"namespace_short_help", []string{"-h"}, true},
		{"apply_help", []string{"apply", "--help"}, true},
		{"discard_help", []string{"discard", "--help"}, true},
		{"unknown_flag", withWord(continuing, "--private-flag"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantCode := 2
			if tc.help {
				wantCode = 0
			}
			calls := 0
			stdout, stderr, code := capturePlanCLI(t, func() int {
				return localUpdateCommand(tc.args, func(localUpdateRequest) int {
					calls++
					return 7
				}, os.Stderr)
			})
			if code != wantCode {
				t.Errorf("exit = %d, want %d", code, wantCode)
			}
			if stdout != "" {
				t.Error("usage wrote to stdout")
			}
			if stderr != localUpdateTestUsage {
				t.Error("stderr differs from the fixed usage")
			}
			if calls != 0 {
				t.Error("usage reached adapter")
			}
		})
	}
	if !maps.Equal(before, lcaTree(t, parent)) {
		t.Fatal("usage changed the cell tree")
	}
}

func TestLocalUpdateRequests(t *testing.T) {
	parent, root := lcaRoot(t)
	dir := filepath.Join(parent, "component set")
	start := localUpdateRequest{operation: "apply", intent: "start", root: root, setDir: dir, releaseTag: "v0.0.348"}
	continuing := localUpdateRequest{operation: "apply", intent: "continue", root: root, releaseTag: "v0.0.348"}
	discard := localUpdateRequest{operation: "discard", root: root, operationID: localUpdateTestID, confirm: "discard-pending-update", releaseTag: "v0.0.348"}
	literalRoot := continuing
	literalRoot.root += " "
	literalOperation := discard
	literalOperation.operationID = " " + localUpdateTestID
	flagValueOperation := discard
	flagValueOperation.operationID = "--flag-like-operation-id"
	development := start
	development.releaseTag = ""
	snapshot := continuing
	snapshot.releaseTag = "v0.0.348-SNAPSHOT"

	rootArg := "--root=" + root
	setArg := "--set=" + dir
	operationArg := "--operation=" + localUpdateTestID
	confirmArg := "--confirm=discard-pending-update"
	for _, tc := range []struct {
		name, build string
		args        []string
		want        localUpdateRequest
	}{
		{"start", "0.0.348", []string{"apply", rootArg, setArg}, start},
		{"continue", "0.0.348", []string{"apply", rootArg}, continuing},
		{"discard", "0.0.348", []string{"discard", rootArg, operationArg, confirmArg}, discard},
		{"start_separate_values", "0.0.348", []string{"apply", "--root", root, "--set", dir}, start},
		{"discard_separate_values", "0.0.348", []string{"discard", "--root", root, "--operation", localUpdateTestID, "--confirm", "discard-pending-update"}, discard},
		{"set_before_root", "0.0.348", []string{"apply", setArg, rootArg}, start},
		{"literal_root", "0.0.348", []string{"apply", rootArg + " "}, literalRoot},
		{"literal_operation", "0.0.348", []string{"discard", rootArg, "--operation= " + localUpdateTestID, confirmArg}, literalOperation},
		{"flag_value_operation", "0.0.348", []string{"discard", rootArg, "--operation", "--flag-like-operation-id", confirmArg}, flagValueOperation},
		{"development", "dev", []string{"apply", rootArg, setArg}, development},
		{"snapshot", "0.0.348-SNAPSHOT", []string{"apply", rootArg}, snapshot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			localUpdateTestBuild(t, tc.build)
			localUpdateTestRequest(t, localUpdateTestRun(t, tc.args), tc.want)
		})
	}
}

func TestLocalUpdateUsageForms(t *testing.T) {
	parent, root := lcaRoot(t)
	dir := filepath.Join(parent, "component set")
	localUpdateTestBuild(t, "0.0.348")
	lines := strings.Split(localUpdateUsage, "\n")
	for index, tc := range []struct {
		name string
		want localUpdateRequest
	}{
		{"start", localUpdateRequest{operation: "apply", intent: "start", root: root, setDir: dir, releaseTag: "v0.0.348"}},
		{"continue", localUpdateRequest{operation: "apply", intent: "continue", root: root, releaseTag: "v0.0.348"}},
		{"discard", localUpdateRequest{operation: "discard", root: root, operationID: localUpdateTestID, releaseTag: "v0.0.348"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(lines) <= index {
				t.Fatal("usage is missing a command form")
			}
			words := strings.Fields(lines[index])
			verb := slices.Index(words, tc.want.operation)
			if verb < 0 {
				t.Fatal("usage form is missing its verb")
			}
			args := words[verb:]
			for i, word := range args {
				name, value, _ := strings.Cut(word, "=")
				switch value {
				case "PATH":
					args[i] = name + "=" + root
				case "DIR":
					args[i] = name + "=" + dir
				case "ID":
					args[i] = name + "=" + localUpdateTestID
				}
			}
			got := localUpdateTestRun(t, args)
			confirmation := got.confirm
			got.confirm = ""
			localUpdateTestRequest(t, got, tc.want)
			if tc.name == "discard" {
				observed := update.DiscardOperation{ID: localUpdateTestID, Generation: 2}
				if _, reason := update.ConsentToDiscard(got.operationID, confirmation, observed); reason != update.DiscardConsentGranted {
					t.Fatal("documented discard was refused at consent")
				}
			}
		})
	}
}

func localUpdateTestBuild(t *testing.T, build string) {
	t.Helper()
	oldVersion := version.Version
	t.Cleanup(func() { version.Version = oldVersion })
	version.Version = build
}

func localUpdateTestRun(t *testing.T, args []string) localUpdateRequest {
	t.Helper()
	var request localUpdateRequest
	calls := 0
	stdout, stderr, code := capturePlanCLI(t, func() int {
		return localUpdateCommand(args, func(got localUpdateRequest) int {
			calls++
			request = got
			return 7
		}, os.Stderr)
	})
	if code != 7 {
		t.Fatal("command did not return the adapter exit code")
	}
	if calls != 1 {
		t.Fatal("adapter was not called exactly once")
	}
	if stdout != "" || stderr != "" {
		t.Fatal("accepted command wrote output")
	}
	return request
}

func localUpdateTestRequest(t *testing.T, got, want localUpdateRequest) {
	t.Helper()
	switch {
	case got.operation != want.operation:
		t.Fatal("adapter operation differs")
	case got.intent != want.intent:
		t.Fatal("adapter intent differs")
	case got.root != want.root:
		t.Fatal("adapter root differs")
	case got.setDir != want.setDir:
		t.Fatal("adapter set directory differs")
	case got.operationID != want.operationID:
		t.Fatal("adapter operation ID differs")
	case got.confirm != want.confirm:
		t.Fatal("adapter confirmation differs")
	case got.releaseTag != want.releaseTag:
		t.Fatal("adapter release tag differs")
	case got != want:
		t.Fatal("adapter request differs")
	}
}

func TestLocalUpdateDispatcherRemainsUnknown(t *testing.T) {
	parent, root := lcaRoot(t)
	dir := filepath.Join(parent, "component set")
	before := lcaTree(t, parent)
	stdout, stderr, code := capturePlanCLI(t, func() int { return localCmd([]string{"unknown-local-verb"}) })
	if code != 2 || stdout != "" || stderr == "" {
		t.Fatal("unknown local verb must give usage on stderr and exit 2")
	}
	rootArg := "--root=" + root
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"bare", []string{"update"}},
		{"start", []string{"update", "apply", rootArg, "--set=" + dir}},
		{"continue", []string{"update", "apply", rootArg}},
		{"discard", []string{"update", "discard", rootArg, "--operation=" + localUpdateTestID, "--confirm=discard-pending-update"}},
		{"help", []string{"update", "--help"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotOut, gotErr, gotCode := capturePlanCLI(t, func() int { return localCmd(tc.args) })
			if gotOut != stdout || gotErr != stderr || gotCode != code {
				t.Fatal("update route differs from the shipped unknown-verb response")
			}
		})
	}
	if !maps.Equal(before, lcaTree(t, parent)) {
		t.Fatal("update route changed the cell tree")
	}
}

func TestLocalUpdateHasNoReferencesOutsideItsFiles(t *testing.T) {
	const commandFile = "local_update_command.go"
	const testFile = "local_update_command_test.go"
	files := token.NewFileSet()
	product, err := parser.ParseFile(files, commandFile, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("package_names", func(t *testing.T) {
		check := func(ident *ast.Ident) {
			if !strings.HasPrefix(ident.Name, "localUpdate") {
				t.Errorf("%s has an unprefixed package name %s", files.Position(ident.Pos()), ident.Name)
			}
		}
		for _, decl := range product.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					check(decl.Name)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						check(spec.Name)
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							check(name)
						}
					}
				}
			}
		}
	})
	t.Run("imports", func(t *testing.T) {
		allowed := []string{"errors", "flag", "io", "path/filepath", "slices"}
		for _, imp := range product.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil || !slices.Contains(allowed, path) {
				t.Errorf("%s has an unexpected import", files.Position(imp.Pos()))
			}
		}
	})
	t.Run("foreign_references", func(t *testing.T) {
		entries, err := os.ReadDir(".")
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || name == commandFile || name == testFile {
				continue
			}
			file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			// Read every platform's files, including tests.
			ast.Inspect(file, func(node ast.Node) bool {
				if ident, ok := node.(*ast.Ident); ok && strings.HasPrefix(ident.Name, "localUpdate") {
					t.Errorf("%s references hidden update identifier %s", files.Position(ident.Pos()), ident.Name)
				}
				return true
			})
		}
	})
}
