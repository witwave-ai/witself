package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const liInsideMessage = "The Witself directory (WITSELF_HOME) is inside the installation. Removing the installation would delete saved sign-ins. Move any saved sign-ins to a private directory outside the installation first. Point WITSELF_HOME outside the installation and run the command again."

func liCheckHomeRefusal(t *testing.T, f liFixture, want localCellReceipt) {
	t.Helper()
	// Snapshot the entire fixture so a link at ~/.witself cannot hide changes
	// to its target, including either of the saved credentials.
	before := lcaTree(t, f.parent)
	called := false
	f.a.status = func(ctx context.Context, root string) (install.StatusResult, error) {
		called = true
		return install.Status(ctx, root)
	}
	f.a.install = func(context.Context, install.Request) (localInstallResult, error) {
		called = true
		return localInstallResult{}, &install.Error{Reason: install.RequestInvalid}
	}
	verb := want.Operation
	out, stderr, code := capturePlanCLI(t, func() int {
		return liCommand(verb)(t.Context(), f.args(verb, "unused"), f.a, []trust.PublicKey{{}}, os.Stdout)
	})
	if !maps.Equal(before, lcaTree(t, f.parent)) {
		t.Fatal("command changed the installation or saved sign-ins")
	}
	if called || os.Getenv("WITSELF_RUNTIME") != "initial" {
		t.Fatal("command reached the cell or changed the runtime")
	}
	liExpect(t, liReceipt(t, code, out, stderr, 1), want)
}

func TestLocalInstallNestedHome(t *testing.T) {
	for _, layout := range []string{"missing", "equal", "relative", "home-alias", "root-alias"} {
		if runtime.GOOS == "windows" && strings.HasSuffix(layout, "-alias") {
			continue
		}
		t.Run(layout, func(t *testing.T) {
			f := liSetup(t)
			home := filepath.Join(f.root, "home", ".witself")
			switch layout {
			case "equal":
				home = f.root
			case "relative":
				t.Chdir(f.parent)
				home = filepath.Join("cell", "home", ".witself")
			case "home-alias", "root-alias":
				link := filepath.Join(f.parent, "alias")
				liMust(t, os.Symlink(f.parent, link))
				if layout == "home-alias" {
					home = filepath.Join(link, "cell", "home", ".witself")
				} else {
					f.root = filepath.Join(link, "cell")
				}
			}
			t.Setenv("WITSELF_HOME", home)
			liCheckHomeRefusal(t, f, localCellReceipt{
				Operation: "install", Outcome: "failed", Reason: "foreign_content", Message: liInsideMessage,
			})
		})
	}
}

func TestLocalInstallRemoveUnresolvedPaths(t *testing.T) {
	for _, verb := range []string{"install", "remove"} {
		for _, path := range []string{"home", "root", "dangling-home", "dangling-root"} {
			if runtime.GOOS == "windows" && strings.HasPrefix(path, "dangling-") {
				continue
			}
			t.Run(verb+"/"+path, func(t *testing.T) {
				f := liSetup(t)
				bad := filepath.Join(f.parent, "bad")
				if strings.HasPrefix(path, "dangling-") {
					liMust(t, os.Symlink("missing", bad))
				} else {
					liMust(t, os.WriteFile(bad, nil, 0600))
				}
				switch path {
				case "home":
					t.Setenv("WITSELF_HOME", bad)
				case "dangling-home":
					t.Setenv("WITSELF_HOME", filepath.Join(bad, "child"))
				default:
					f.root = filepath.Join(bad, "child")
				}
				liCheckHomeRefusal(t, f, localCellReceipt{
					Operation: verb, Outcome: "refused", Reason: "request_invalid",
				})
			})
		}
	}
}

func TestLocalInstallHomePrefixSibling(t *testing.T) {
	f := liSetup(t)
	t.Setenv("WITSELF_HOME", f.root+"-accounts")
	if got := f.call(t.Context(), t, "install", "test", 0); got.AccountID != liAccount {
		t.Fatal("a sibling with the same path prefix should allow installation")
	}
}

func TestLocalInstallRemoveHomeReference(t *testing.T) {
	doc, err := os.ReadFile(commandSurfaceDoc)
	liMust(t, err)
	for _, verb := range []string{"install", "remove"} {
		_, section, found := strings.Cut(strings.ReplaceAll(string(doc), "\r\n", "\n"), "\n### `witself local "+verb+"`\n")
		section, _, _ = strings.Cut(section, "\n### ")
		if !found || !strings.Contains(section, "WITSELF_HOME") || !strings.Contains(section, "foreign_content") {
			t.Errorf("local %s must document the Witself directory restriction and reason", verb)
		}
	}
}
