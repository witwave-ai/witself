package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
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

func TestLocalInstallRemoveLinkedRoot(t *testing.T) {
	f := liSetup(t)
	liMust(t, os.Symlink(f.dir, f.root))
	liCheckHomeRefusal(t, f, localCellReceipt{
		Operation: "install", Outcome: "refused", Reason: "unreadable",
		Message: "This root cannot be used. It must be absent, or an empty directory that you own with mode 0700, and not a link. If it has content, it may still hold an installation, so do not delete it before you know what it is.",
	})
	liCheckHomeRefusal(t, f, localCellReceipt{Operation: "remove", Outcome: "refused", Reason: "request_invalid"})
}
