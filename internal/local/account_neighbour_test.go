package local

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestDeleteUppercaseFlatNeighbour(t *testing.T) {
	for _, kind := range []string{"hardlink", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			link := os.Link
			if kind == "symlink" {
				if runtime.GOOS == "windows" {
					t.Skip("symbolic links require a privilege")
				}
				link = os.Symlink
			}
			home := configTestHome(t)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			accounts := filepath.Join(home, "tokens", "accounts")
			signInCheck(t, link(filepath.Join(accounts, "test", "owner.token"), filepath.Join(accounts, "OTHER.token")))
			checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, `"OTHER"`)
		})
	}
}

func TestDeleteSearchOnlyNeighbour(t *testing.T) {
	t.Run("Windows", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("requires a Windows directory ACL denying list but allowing traversal")
		}
		checkSearchOnlyNeighbour(t)
	})
	t.Run("Unix", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("mode 0300 does not prevent this user from listing files")
		}
		checkSearchOnlyNeighbour(t)
	})
}

func checkSearchOnlyNeighbour(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name, restricted, token string
	}{
		{"other", "operators", "operators/ci.token"},
		{"other", "realms", "realms/default/agents/default.token"},
		{"other", "realms/default/agents", "realms/default/agents/default.token"},
		{"other", "agents", "agents/ci.token"},
		{"OTHER", "operators", "operators/ci.token"},
		{"lost+found", "operators", "operators/ci.token"},
	} {
		t.Run(tc.name+"/"+tc.restricted, func(t *testing.T) {
			home := configTestHome(t)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			if tc.name == "OTHER" {
				cfg, err := Load()
				signInCheck(t, err)
				cfg.Accounts[tc.name] = Account{ID: "acc_other"}
				signInCheck(t, write(cfg))
			}
			accounts := filepath.Join(home, "tokens", "accounts")
			path := filepath.Join(accounts, tc.name, tc.token)
			dir := filepath.Join(accounts, tc.name, tc.restricted)
			signInCheck(t, os.MkdirAll(filepath.Dir(path), 0700))
			signInCheck(t, os.Link(filepath.Join(accounts, "test", "owner.token"), path))
			before := deletionSnapshot(t, home)
			for _, check := range []func(string) error{CheckDelete, Delete} {
				err := func() error {
					defer restrictNeighbourListing(t, dir)()
					if _, err := os.ReadDir(dir); !errors.Is(err, os.ErrPermission) {
						// An elevated Windows administrator lists through a deny entry.
						t.Skip("this user can list a directory whose permissions deny listing")
					}
					if _, err := os.Stat(path); err != nil {
						t.Fatal("fixture prevented token lookup")
					}
					return check("test")
				}()
				if tc.name == "lost+found" {
					signInCheck(t, err)
					continue
				}
				if !errors.Is(err, ErrTokenFolderUnchecked) || !strings.Contains(err.Error(), strconv.Quote(filepath.Join(tc.name, tc.restricted))) ||
					!strings.Contains(err.Error(), "nothing was deleted") || !strings.Contains(err.Error(), "Restore list permission") ||
					!strings.Contains(err.Error(), "chmod u+r") || !strings.Contains(err.Error(), "try again") {
					t.Fatal("searchable but unlisted neighbour not identified")
				}
				if !maps.Equal(before, deletionSnapshot(t, home)) {
					t.Fatal("refusal changed home")
				}
			}
		})
	}
}

func TestDeleteFlatAccountSpelling(t *testing.T) {
	home := configTestHome(t)
	signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
	accounts := filepath.Join(home, "tokens", "accounts")
	dir := filepath.Join(accounts, "test")
	upper := filepath.Join(accounts, "TEST.token")
	signInCheck(t, os.Rename(filepath.Join(dir, "owner.token"), upper))
	signInCheck(t, os.RemoveAll(dir))
	_, err := os.Lstat(dir + ".token")
	if errors.Is(err, os.ErrNotExist) {
		// Two names on a case-sensitive disk can still share an inode.
		signInCheck(t, os.Link(upper, dir+".token"))
		checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, `"TEST"`)
		return
	}
	signInCheck(t, err)
	signInCheck(t, Delete("test"))
	if _, err := os.Lstat(upper); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("case-folded flat file was not removed")
	}
}
