package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const liInsideMessage = "The Witself directory (WITSELF_HOME) is inside the installation. Removing the installation would delete saved sign-ins. Move any saved sign-ins to a private directory outside the installation first. Point WITSELF_HOME outside the installation and run the command again."

const liNoWindowsInstall = "the local installation is not offered on Windows"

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

// Some refusals belong to sign-in validation or the engine, after the
// nesting check. They must still leave the fixture and runtime untouched.
func liCheckUnchanged(t *testing.T, f liFixture, want localCellReceipt) {
	t.Helper()
	before := lcaTree(t, f.parent)
	got := f.call(t.Context(), t, want.Operation, "unused", 1)
	if !maps.Equal(before, lcaTree(t, f.parent)) || os.Getenv("WITSELF_RUNTIME") != "initial" {
		t.Fatal("refusal changed the fixture or runtime")
	}
	liExpect(t, got, want)
}

func TestLocalInstallNestedHome(t *testing.T) {
	for _, layout := range []string{"missing", "equal", "relative", "home-alias", "root-alias"} {
		t.Run(layout, func(t *testing.T) {
			if strings.HasSuffix(layout, "-alias") {
				needLinks(t)
			}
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
			t.Run(verb+"/"+path, func(t *testing.T) {
				if strings.HasPrefix(path, "dangling-") {
					needLinks(t)
				}
				if runtime.GOOS == "windows" && verb == "install" && path == "dangling-home" {
					t.Skip(liNoWindowsInstall)
				}
				f := liSetup(t)
				bad := filepath.Join(f.parent, "bad")
				if strings.HasPrefix(path, "dangling-") {
					liMust(t, os.Symlink("missing", bad))
				} else {
					liMust(t, os.WriteFile(bad, nil, 0600))
				}
				want := localCellReceipt{Operation: verb, Outcome: "refused", Reason: "request_invalid"}
				switch path {
				case "home":
					t.Setenv("WITSELF_HOME", bad)
					liCheckHomeRefusal(t, f, want)
				case "dangling-home":
					t.Setenv("WITSELF_HOME", filepath.Join(bad, "child"))
					// A missing suffix should reach the ordinary engine checks.
					f.a.install = func(context.Context, install.Request) (localInstallResult, error) {
						return localInstallResult{}, &install.Error{Reason: install.SetRefused, SetReason: trust.ReasonNoTrustRoot}
					}
					f.a.status = func(context.Context, string) (install.StatusResult, error) {
						return install.StatusResult{}, install.StatusNotInstalled
					}
					if verb == "install" {
						want.Reason, want.SetReason, want.Message = "set_refused", "no_trust_root", liNoTrust
					} else {
						want.Reason, want.Message = "not_installed", liNotInstalled
					}
					liCheckUnchanged(t, f, want)
				default:
					f.root = filepath.Join(bad, "child")
					f.a = localCellAdapter()
					if runtime.GOOS != "linux" || verb == "install" && runtime.GOARCH != "amd64" {
						want.Reason = "unsupported"
					}
					liCheckUnchanged(t, f, want)
				}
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

// Preserve the spelling passed by the user. filepath.Join would erase the
// parent traversal that distinguishes the two directories in these fixtures.
func TestLocalHomeLinkOrder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip(liNoWindowsInstall)
	}
	for _, layout := range []string{"absolute", "relative", "linked-cwd", "link-target", "dangling", "raw-spaces"} {
		t.Run(layout, func(t *testing.T) {
			f := liSetup(t)
			child := filepath.Join(f.root, "home", "child")
			liMust(t, os.MkdirAll(child, 0700))
			link := filepath.Join(f.parent, "alias")
			liMust(t, os.Symlink(child, link))
			home := link + "/../.witself"
			switch layout {
			case "relative":
				t.Chdir(f.parent)
				home = "./alias//../.witself"
			case "linked-cwd":
				t.Chdir(link)
				t.Setenv("PWD", link)
				home = "../.witself"
			case "link-target":
				home = f.home
				liMust(t, os.Symlink("alias/../.witself", home))
			case "dangling":
				home = f.home
				liMust(t, os.Symlink("cell/home/missing/.witself", home))
			case "raw-spaces":
				t.Chdir(f.parent)
				home = " alias "
				liMust(t, os.Symlink("cell/home/.witself", home))
			}
			t.Setenv("WITSELF_HOME", home)
			for _, verb := range []string{"install", "remove"} {
				t.Run(verb, func(t *testing.T) {
					liCheckHomeRefusal(t, f, localCellReceipt{
						Operation: verb, Outcome: "failed", Reason: "foreign_content", Message: liInsideMessage,
					})
				})
			}
			parent, err := filepath.EvalSymlinks(filepath.Dir(child))
			liMust(t, err)
			if layout == "dangling" {
				parent = filepath.Join(parent, "missing")
			}
			if got, err := localPhysicalDirectory(home); err != nil || got != filepath.Join(parent, ".witself") {
				t.Fatal("wrong physical directory or missing suffix")
			}
		})
	}
}

func TestLocalHomeTraversalErrors(t *testing.T) {
	for _, layout := range []string{"missing-parent", "file-parent", "loop", "dangling-parent", "permission"} {
		t.Run(layout, func(t *testing.T) {
			if layout == "loop" || layout == "dangling-parent" {
				needLinks(t)
			}
			f := liSetup(t)
			bad := filepath.Join(f.parent, "bad")
			home := bad + "/../.witself"
			switch layout {
			case "file-parent":
				liMust(t, os.WriteFile(bad, nil, 0600))
			case "loop":
				liMust(t, os.Symlink("bad", bad))
				home = bad
			case "dangling-parent":
				liMust(t, os.Symlink("missing/../.witself", bad))
				home = bad
			case "permission":
				dir := t.TempDir()
				liMust(t, os.Chmod(dir, 0))
				t.Cleanup(func() { liMust(t, os.Chmod(dir, 0700)) })
				home = dir + "/../.witself"
				if _, err := os.Stat(home); !os.IsPermission(err) {
					t.Skip("host can search a directory with mode 0000")
				}
			}
			t.Setenv("WITSELF_HOME", home)
			if layout == "missing-parent" || layout == "file-parent" || layout == "permission" {
				// The path as written cannot be followed. The cleaned path, where
				// files are saved, is outside the root.
				if inside, err := localHomeInsideInstallation(f.root); inside || err != nil {
					t.Fatalf("%s: inside=%v err=%v, want false, nil", layout, inside, err)
				}
				return
			}
			for _, verb := range []string{"install", "remove"} {
				liCheckHomeRefusal(t, f, localCellReceipt{Operation: verb, Outcome: "refused", Reason: "request_invalid"})
			}
		})
	}
}

func TestLocalHomeLinkLimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip(liNoWindowsInstall)
	}
	f := liSetup(t)
	parent, err := filepath.EvalSymlinks(f.parent)
	liMust(t, err)
	target := "cell"
	for i := 1; i <= 41; i++ {
		name := "link" + strconv.Itoa(i)
		liMust(t, os.Symlink(target, filepath.Join(parent, name)))
		target = name
	}
	t.Setenv("WITSELF_HOME", filepath.Join(parent, "link40"))
	liCheckHomeRefusal(t, f, localCellReceipt{Operation: "install", Outcome: "failed", Reason: "foreign_content", Message: liInsideMessage})
	t.Setenv("WITSELF_HOME", filepath.Join(parent, "link41"))
	liCheckHomeRefusal(t, f, localCellReceipt{Operation: "install", Outcome: "refused", Reason: "request_invalid"})
}

func TestLocalHomeReverseNesting(t *testing.T) {
	f := liSetup(t)
	f.root = filepath.Join(f.home, "cell")
	inside, err := localHomeInsideInstallation(f.root)
	if err != nil || inside {
		t.Fatal("a root below the Witself directory must be allowed")
	}
}
