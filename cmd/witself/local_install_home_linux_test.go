package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestLocalRemoveNestedHome(t *testing.T) {
	for _, layout := range []string{"nested", "default-symlink", "equal", "top-level"} {
		t.Run(layout, func(t *testing.T) {
			f := liSetup(t)
			f.a = localCellAdapter()
			liMust(t, trust.CreateInstallation(t.Context(), f.root, liID))
			home := filepath.Join(f.root, "home", ".witself")
			switch layout {
			case "equal":
				home = f.root
			case "top-level":
				home = filepath.Join(f.root, ".witself")
			}
			t.Setenv("HOME", f.parent)
			t.Setenv("WITSELF_HOME", home)
			liSave(t, "neighbor")
			if layout == "default-symlink" {
				liMust(t, os.Symlink(home, f.home))
				t.Setenv("WITSELF_HOME", "")
			}
			liCheckHomeRefusal(t, f, localCellReceipt{
				Operation: "remove", Outcome: "failed", Reason: "foreign_content", Message: liInsideMessage,
			})
		})
	}
}

func TestLocalRemoveRootInsideHome(t *testing.T) {
	f := liSetup(t)
	liSave(t, "neighbor")
	before := lcaTree(t, f.home)
	f.root = filepath.Join(f.home, "cell")
	liMust(t, trust.CreateInstallation(t.Context(), f.root, liID))
	out, stderr, code := capturePlanCLI(t, func() int {
		return run(append([]string{"local", "remove"}, f.args("remove", "unused")...))
	})
	if _, err := os.Lstat(f.root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cell survived removal")
	}
	liExpect(t, liReceipt(t, code, out, stderr, 0), localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: "absent", Message: liAbsent})
	if !maps.Equal(before, lcaTree(t, f.home)) {
		t.Fatal("removing the cell changed neighboring sign-ins or config.json")
	}
	cfg, err := local.Load()
	liMust(t, err)
	if cfg.Accounts["neighbor"].ID != liAccount {
		t.Fatal("neighboring account missing")
	}
}

const liUnreadableRoot = "This root cannot be used. It must be absent, or an empty directory that you own with mode 0700, and not a link. If it has content, it may still hold an installation, so do not delete it before you know what it is."

func TestLocalInstallRemoveLinkedRoot(t *testing.T) {
	f := liSetup(t)
	liMust(t, os.Symlink(f.dir, f.root))
	f.a = localCellAdapter()
	want := localCellReceipt{
		Operation: "install", Outcome: "refused", Reason: "unreadable",
		Message: liUnreadableRoot,
	}
	if runtime.GOARCH != "amd64" {
		want.Reason, want.Message = "unsupported", ""
	}
	liCheckUnchanged(t, f, want)
	liCheckUnchanged(t, f, localCellReceipt{Operation: "remove", Outcome: "refused", Reason: "request_invalid"})
}

func TestLocalRemoveHomeLinkOrder(t *testing.T) {
	for _, layout := range []string{"inside", "outside"} {
		t.Run(layout, func(t *testing.T) {
			f := liSetup(t)
			f.a = localCellAdapter()
			liMust(t, trust.CreateInstallation(t.Context(), f.root, liID))
			cellHome := filepath.Join(f.root, "home")
			liMust(t, os.MkdirAll(cellHome, 0700))
			target, origin := cellHome, f.parent
			if layout == "outside" {
				target, origin = origin, target
			}
			actual := filepath.Join(target, ".witself")
			t.Setenv("WITSELF_HOME", actual)
			liSave(t, "neighbor")
			child := filepath.Join(target, "child")
			liMust(t, os.Mkdir(child, 0700))
			link := filepath.Join(origin, "alias")
			liMust(t, os.Symlink(child, link))
			raw := link + "/../.witself"
			info, err := os.Stat(raw)
			liMust(t, err)
			saved, err := os.Stat(actual)
			liMust(t, err)
			if !os.SameFile(info, saved) {
				t.Fatal("raw path does not reach the saved home")
			}
			t.Setenv("WITSELF_HOME", raw)
			if layout == "inside" {
				liCheckUnchanged(t, f, localCellReceipt{Operation: "remove", Outcome: "failed", Reason: "foreign_content", Message: liInsideMessage})
				return
			}
			before := lcaTree(t, actual)
			// A free-name refusal proves install also lets the outside home through.
			f.a.free = func(string) error { return local.ErrNameTaken }
			liCheckUnchanged(t, f, localCellReceipt{Operation: "install", Outcome: "refused", Reason: "name_taken", Message: liTaken})
			f.a = localCellAdapter()
			liExpect(t, f.call(t.Context(), t, "remove", "unused", 0), localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: "absent", Message: liAbsent})
			if _, err := os.Lstat(f.root); !errors.Is(err, os.ErrNotExist) || !maps.Equal(before, lcaTree(t, actual)) {
				t.Fatal("expected only the cell to be removed")
			}
		})
	}
}

func TestLocalRemoveDanglingHome(t *testing.T) {
	f := liSetup(t)
	f.a = localCellAdapter()
	liMust(t, trust.CreateInstallation(t.Context(), f.root, liID))
	liMust(t, os.Symlink("missing", f.home))
	// Install's own private-directory check rejects a final link. Load treats
	// the absent config as empty, so removal can still succeed.
	t.Run("install", func(t *testing.T) {
		liCheckUnchanged(t, f, localCellReceipt{Operation: "install", Outcome: "refused", Reason: "sign_in_unavailable", Message: liUnavailable})
	})
	liExpect(t, f.call(t.Context(), t, "remove", "unused", 0), localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: "absent", Message: liAbsent})
	if _, err := os.Lstat(f.root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cell survived removal")
	}
	if target, err := os.Readlink(f.home); err != nil || target != "missing" {
		t.Fatal("removal changed the link")
	}
	if _, err := os.Stat(f.home); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("removal created the link target")
	}
}

func TestLocalUnresolvedRoot(t *testing.T) {
	for _, layout := range []string{"linked", "nonclean-link", "nonclean-cell", "dangling", "loop", "file-parent"} {
		t.Run(layout, func(t *testing.T) {
			f := liSetup(t)
			f.a = localCellAdapter()
			liMust(t, trust.CreateInstallation(t.Context(), f.root, liID))
			link := filepath.Join(f.parent, "alias")
			want := localCellReceipt{Operation: "install", Outcome: "refused", Reason: "request_invalid"}
			switch layout {
			case "linked", "nonclean-link":
				liMust(t, os.Symlink(f.root, link))
				f.root = link
				if layout == "nonclean-link" {
					f.root = f.parent + "/./alias"
				}
			case "nonclean-cell":
				f.root += "/."
			case "dangling":
				liMust(t, os.Symlink("missing", link))
				f.root = filepath.Join(link, "cell")
			case "loop":
				liMust(t, os.Symlink("alias", link))
				f.root = filepath.Join(link, "cell")
			case "file-parent":
				liMust(t, os.WriteFile(link, nil, 0600))
				f.root = filepath.Join(link, "cell")
			}
			if _, err := lockfile.InstallationPhysicalPath(f.root); err == nil {
				t.Fatal("fixture must be an unresolved installation root")
			}
			// Bypass the CLI and Status. Even with the correct ID and a real
			// installation behind the alias, Remove itself must refuse first.
			before := lcaTree(t, f.parent)
			_, err := install.Remove(t.Context(), install.RemoveRequest{Root: f.root, InstallationID: liID})
			if !errors.Is(err, install.RemoveRequestInvalid) || !maps.Equal(before, lcaTree(t, f.parent)) {
				t.Fatal("remove engine must reject an unresolved root without changing files")
			}
			if layout == "linked" {
				want.Reason = "unreadable"
				want.Message = liUnreadableRoot
			}
			if runtime.GOARCH != "amd64" {
				want.Reason, want.Message = "unsupported", ""
			}
			liCheckUnchanged(t, f, want)
			liCheckUnchanged(t, f, localCellReceipt{Operation: "remove", Outcome: "refused", Reason: "request_invalid"})

			// The engine's root error must not displace earlier account checks.
			config := liPrivateParents(t, f.parent, ".witself/config.json")
			liMust(t, lcaPrivateFile(config, []byte(`{"accounts":{"unused":{"id":"old"}}}`)))
			t.Run("taken", func(t *testing.T) {
				liCheckUnchanged(t, f, localCellReceipt{Operation: "install", Outcome: "refused", Reason: "name_taken", Message: liTaken})
			})
			liMust(t, os.WriteFile(config, []byte("{"), 0600))
			for _, verb := range []string{"install", "remove"} {
				t.Run("malformed/"+verb, func(t *testing.T) {
					liCheckUnchanged(t, f, localCellReceipt{Operation: verb, Outcome: "refused", Reason: "sign_in_unavailable", Message: liUnavailable})
				})
			}
		})
	}
}
