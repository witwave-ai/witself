package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func liHomeBinding(t *testing.T, dir string) {
	t.Helper()
	liMust(t, os.MkdirAll(dir, 0700))
	liMust(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"accounts":{"neighbor":{"id":"old"}}}`), 0600))
}

func liCheckHomeBinding(t *testing.T) {
	t.Helper()
	cfg, err := local.Load()
	liMust(t, err)
	if cfg.Accounts["neighbor"].ID != "old" {
		t.Fatal("saved account missing from the directory used by the CLI")
	}
}

func liHomeCLI(t *testing.T, f liFixture, name string, exit int, want localCellReceipt) {
	t.Helper()
	out, stderr, code := capturePlanCLI(t, func() int {
		return run(append([]string{"local", want.Operation}, f.args(want.Operation, name)...))
	})
	liExpect(t, liReceipt(t, code, out, stderr, exit), want)
}

func liOutsideHome(t *testing.T, f liFixture, root string) {
	t.Helper()
	want := localCellReceipt{Operation: "install", Outcome: "refused", Reason: "unfinished", Message: "An earlier installation or removal did not finish, or one is still running. If none is running, get its ID with witself local status, remove it with witself local remove, then install again."}
	if runtime.GOARCH != "amd64" {
		want.Reason, want.Message = "unsupported", ""
	}
	liHomeCLI(t, f, "unused", 1, want)
	liHomeCLI(t, f, "unused", 0, localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: "absent", Message: liAbsent})
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("installation survived removal")
	}
}

// Opening the home and loading its config are independent witnesses. In the
// split cases only one reaches the installation, and both must be protected.
func TestLocalHomePaths(t *testing.T) {
	for _, layout := range []string{"raw-inside", "clean-inside", "relative-clean", "cwd-inside", "cwd-outside"} {
		t.Run(layout, func(t *testing.T) {
			f := liSetup(t)
			liMust(t, trust.CreateInstallation(t.Context(), f.root, liID))
			cell := filepath.Join(f.root, "home")
			liMust(t, os.MkdirAll(cell, 0700))
			target, origin := cell, f.parent
			if layout == "clean-inside" || layout == "relative-clean" || layout == "cwd-outside" {
				target, origin = origin, target
			}
			child, alias := filepath.Join(target, "work"), filepath.Join(origin, "alias")
			liMust(t, os.Mkdir(child, 0700))
			liMust(t, os.Symlink(child, alias))
			raw, saved := filepath.Join(target, ".witself"), filepath.Join(origin, ".witself")
			home := alias + "/../.witself"
			switch layout {
			case "cwd-inside", "cwd-outside":
				t.Chdir(alias)
				t.Setenv("PWD", alias)
				home, saved = "../.witself", raw
			case "relative-clean":
				// Cleaning leaves a leading ".." which must use the physical cwd.
				wd, link := filepath.Join(cell, "wd"), filepath.Join(f.parent, "link")
				liMust(t, os.Mkdir(wd, 0700))
				liMust(t, os.Symlink(wd, link))
				t.Chdir(link)
				t.Setenv("PWD", link)
				home = "../alias/../.witself"
			}
			if raw != saved {
				liMust(t, os.Mkdir(raw, 0700))
				liMust(t, os.WriteFile(filepath.Join(raw, "config.json"), []byte(`{"accounts":{}}`), 0600))
			}
			liHomeBinding(t, saved)
			t.Setenv("WITSELF_HOME", home)
			selected, err := local.Home()
			liMust(t, err)
			actual, err := os.Stat(selected)
			liMust(t, err)
			expected, err := os.Stat(raw)
			liMust(t, err)
			if !os.SameFile(actual, expected) {
				t.Fatal("opening the selected home reached the wrong directory")
			}
			liCheckHomeBinding(t)
			if layout == "cwd-outside" {
				liOutsideHome(t, f, f.root)
				liCheckHomeBinding(t)
				return
			}
			before := lcaTree(t, f.parent)
			for _, verb := range []string{"install", "remove"} {
				t.Run(verb, func(t *testing.T) {
					liHomeCLI(t, f, "unused", 1, localCellReceipt{Operation: verb, Outcome: "failed", Reason: "foreign_content", Message: liInsideMessage})
					if !maps.Equal(before, lcaTree(t, f.parent)) || os.Getenv("WITSELF_RUNTIME") != "initial" {
						t.Fatal("nested home refusal changed files or runtime")
					}
				})
			}
		})
	}
}

func TestLocalHomeOutside(t *testing.T) {
	for _, layout := range []string{"prefix", "reverse", "sibling", "root-alias", "home-ancestor", "trailing", "parent", "missing", "bad-before-parent"} {
		t.Run(layout, func(t *testing.T) {
			// The control socket must fit in 107 bytes below the root. A gate's
			// private TMPDIR plus the test's name can exceed that.
			short, err := os.MkdirTemp("/tmp", "li-")
			liMust(t, err)
			t.Cleanup(func() { liMust(t, os.RemoveAll(short)) })
			t.Setenv("TMPDIR", short)
			t.Setenv("GOTMPDIR", "")
			f := liSetup(t)
			root, home := f.root, f.home
			liMust(t, trust.CreateInstallation(t.Context(), root, liID))
			switch layout {
			case "prefix":
				home = root + "-data"
			case "reverse":
				home = f.parent
				liMust(t, os.Chmod(home, 0700))
			case "root-alias", "home-ancestor":
				alias := filepath.Join(f.parent, "alias")
				liMust(t, os.Symlink(f.parent, alias))
				if layout == "root-alias" {
					f.root = filepath.Join(alias, "cell")
				} else {
					home = filepath.Join(alias, ".witself")
				}
			case "trailing":
				home += "/"
			case "parent":
				home = f.dir + "/../.witself"
			case "missing":
				home = filepath.Join(home, "absent", "child")
			case "bad-before-parent":
				// The kernel cannot traverse "bad", so files live at the cleaned path.
				home = f.dir + "/bad/../.witself"
			}
			t.Setenv("WITSELF_HOME", home)
			switch layout {
			case "missing":
			case "bad-before-parent":
				// Creating the path as written would create "bad" as well.
				liHomeBinding(t, filepath.Clean(home))
				if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the path as written must not resolve: %v", err)
				}
			default:
				liHomeBinding(t, home)
			}
			liOutsideHome(t, f, root)
			if layout != "missing" {
				liCheckHomeBinding(t)
			}
		})
	}
}

func TestLocalHomeGuard(t *testing.T) {
	for _, layout := range []string{"equal", "chain", "suffix", "parent", "relative", "raw-error", "clean-error", "raw-inside-clean-error", "both-error"} {
		t.Run(layout, func(t *testing.T) {
			f := liSetup(t)
			liMust(t, trust.CreateInstallation(t.Context(), f.root, liID))
			cell := filepath.Join(f.root, "home")
			home := filepath.Join(cell, ".witself")
			liHomeBinding(t, home)
			want := localCellReceipt{Outcome: "failed", Reason: "foreign_content", Message: liInsideMessage}
			switch layout {
			case "equal":
				home = f.root + "//"
			case "chain":
				liMust(t, os.Symlink("cell/home", filepath.Join(f.parent, "first")))
				liMust(t, os.Symlink("first", filepath.Join(f.parent, "second")))
				home = filepath.Join(f.parent, "second", ".witself") + "/"
			case "suffix":
				home = filepath.Join(home, "absent", "more")
			case "parent":
				liMust(t, os.Mkdir(filepath.Join(cell, "sibling"), 0700))
				home = cell + "/sibling/../.witself/"
			case "relative":
				t.Chdir(f.dir)
				home = "../cell/home/.witself"
			case "raw-error":
				// The raw spelling cannot be traversed; the cleaned one is inside.
				home = cell + "/missing/../.witself"
			case "both-error":
				liMust(t, os.WriteFile(filepath.Join(f.parent, "file"), nil, 0600))
				home = filepath.Join(f.parent, "file", ".witself")
				want = localCellReceipt{Outcome: "refused", Reason: "request_invalid"}
			case "clean-error", "raw-inside-clean-error":
				target := f.dir
				if layout == "raw-inside-clean-error" {
					target = cell
				}
				child := filepath.Join(target, "child")
				liMust(t, os.Mkdir(child, 0700))
				liMust(t, os.Symlink(child, filepath.Join(f.parent, "alias")))
				liMust(t, os.WriteFile(f.home, nil, 0600))
				home = f.parent + "/alias/../.witself"
				want = localCellReceipt{Outcome: "refused", Reason: "request_invalid"}
			}
			t.Setenv("WITSELF_HOME", home)
			// No action, even a read of the account store, should be reached.
			f.a = localCellActions{}
			for _, verb := range []string{"install", "remove"} {
				want.Operation = verb
				liCheckUnchanged(t, f, want)
			}
		})
	}
}

func TestLocalHomeRoots(t *testing.T) {
	for _, layout := range []string{"root-slash", "root-parent", "nonclean-link", "linked"} {
		t.Run(layout, func(t *testing.T) {
			f := liSetup(t)
			home := f.home
			if layout == "linked" || layout == "nonclean-link" {
				liMust(t, os.Symlink(f.dir, f.root))
			} else {
				liMust(t, trust.CreateInstallation(t.Context(), f.root, liID))
				home = filepath.Join(f.root, "home", ".witself")
			}
			liHomeBinding(t, home)
			t.Setenv("WITSELF_HOME", home)
			switch layout {
			case "root-slash":
				f.root += "/"
			case "root-parent", "nonclean-link":
				f.root = f.dir + "/../cell"
			}
			before := lcaTree(t, f.parent)
			for _, verb := range []string{"install", "remove"} {
				want := localCellReceipt{Operation: verb, Outcome: "refused", Reason: "request_invalid"}
				if verb == "install" && layout == "linked" {
					want.Reason, want.Message = "unreadable", liUnreadableRoot
				}
				if verb == "install" && runtime.GOARCH != "amd64" {
					want.Reason, want.Message = "unsupported", ""
				}
				liHomeCLI(t, f, "unused", 1, want)
				if !maps.Equal(before, lcaTree(t, f.parent)) || os.Getenv("WITSELF_RUNTIME") != "initial" {
					t.Fatal("unresolved root refusal changed files or runtime")
				}
			}
			// An invalid root still leaves the earlier sign-in checks in force.
			liHomeCLI(t, f, "neighbor", 1, localCellReceipt{Operation: "install", Outcome: "refused", Reason: "name_taken", Message: liTaken})
			liMust(t, os.WriteFile(filepath.Join(home, "config.json"), []byte("{"), 0600))
			liHomeCLI(t, f, "unused", 1, localCellReceipt{Operation: "remove", Outcome: "refused", Reason: "sign_in_unavailable", Message: liUnavailable})
		})
	}
}
