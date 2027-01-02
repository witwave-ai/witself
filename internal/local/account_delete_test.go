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
	"testing/synctest"
)

// Include file contents, link targets, empty directories and modes. Never
// print the snapshot, even for these synthetic accounts.
func deletionSnapshot(t *testing.T, home string) map[string]string {
	t.Helper()
	tree := make(map[string]string)
	signInCheck(t, filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var value string
		switch {
		case runtime.GOOS == "windows" && info.Mode().IsRegular() && (path == filepath.Join(home, configLockFile) ||
			path == filepath.Join(home, "journal", "account-provision", accountProvisionJournalLockFile)):
			// Nobody can read a locked file there.
			value = strconv.FormatInt(info.Size(), 10)
		case info.Mode().IsRegular():
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			value = string(raw)
		case info.Mode()&os.ModeSymlink != 0:
			value, err = os.Readlink(path)
		}
		tree[path] = info.Mode().String() + value
		return err
	}))
	return tree
}

func checkDeleteRefusal(t *testing.T, home string, want error, entry string) {
	t.Helper()
	before := deletionSnapshot(t, home)
	for _, check := range []func(string) error{CheckDelete, Delete} {
		err := check("test")
		if !errors.Is(err, want) || !strings.Contains(err.Error(), entry) || !strings.Contains(err.Error(), "nothing was deleted") {
			t.Fatal("wrong refusal or missing entry")
		}
		if !maps.Equal(before, deletionSnapshot(t, home)) {
			t.Fatal("refusal changed home")
		}
	}
}

func TestDeleteSharedTokens(t *testing.T) {
	for _, tc := range []struct {
		link, target string
	}{
		{"other/realms", "test/realms"},
		{"other/realms/default", "test/realms/default"},
		{"other/realms/default/agents", "test/realms/default/agents"},
		{"other/owner.token", "test/owner.token"},
		{"other/realms/default/agents/default.token", "test/realms/default/agents/default.token"},
		{"other/agents", "test/realms/default/agents"},
		{"other.token", "test/owner.token"},
		{"test", "other/realms/default"},
	} {
		t.Run(tc.link, func(t *testing.T) {
			needLinks(t)
			home := configTestHome(t)
			accounts := filepath.Join(home, "tokens", "accounts")
			first := "test"
			if tc.link == "test" {
				first = "other"
			}
			signInCheck(t, SaveLocalSignIn(first, signInTestAccount(), signInOperator, signInAgent))
			link := filepath.Join(accounts, tc.link)
			signInCheck(t, os.MkdirAll(filepath.Dir(link), 0700))
			signInCheck(t, os.Symlink(filepath.Join(accounts, tc.target), link))
			checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, "")
		})
	}
	t.Run("flat-only-hardlink", func(t *testing.T) {
		home := configTestHome(t)
		signInCheck(t, SaveLocalSignIn("other", signInTestAccount(), signInOperator, signInAgent))
		accounts := filepath.Join(home, "tokens", "accounts")
		signInCheck(t, os.Link(filepath.Join(accounts, "other", "owner.token"), filepath.Join(accounts, "test.token")))
		checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, "")
	})
}

func TestDeleteLinkAdvice(t *testing.T) {
	const want = "the token folder of this account contains a link or is shared with another account; nothing was deleted. If another account uses these files, first replace its link with a real copy of them, because this command deletes them. Remove any other link, then run the command again. Do not delete the files behind a link by hand"
	if ErrTokenFolderUnsafe.Error() != want {
		t.Fatal("link advice must protect the other account's only tokens")
	}
}

func TestDeleteNeighbour(t *testing.T) {
	for _, target := range []string{"other", "test/owner.token/child", "missing", "test"} {
		t.Run(target, func(t *testing.T) {
			needLinks(t)
			home := configTestHome(t)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			accounts := filepath.Join(home, "tokens", "accounts")
			link := "other"
			if target == "test" {
				link = "TEST"
				if _, err := os.Lstat(filepath.Join(accounts, link)); err == nil {
					t.Skip("case-folding filesystem cannot create a distinct alias")
				}
			}
			signInCheck(t, os.Symlink(target, filepath.Join(accounts, link)))
			switch {
			case target == "missing", runtime.GOOS == "windows" && target == "test/owner.token/child":
				// Windows also calls a path that leads through a file missing.
				signInCheck(t, Delete("test"))
			case target == "test":
				checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, "")
			default:
				checkDeleteRefusal(t, home, ErrTokenFolderUnchecked, "other")
			}
		})
	}
	t.Run("case-folded", func(t *testing.T) {
		home := configTestHome(t)
		signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
		dir := filepath.Join(home, "tokens", "accounts", "test")
		upper := filepath.Join(filepath.Dir(dir), "TEST")
		if _, err := os.Lstat(upper); errors.Is(err, os.ErrNotExist) {
			t.Skip("filesystem distinguishes case")
		}
		signInCheck(t, os.Rename(dir, dir+"-temp"))
		signInCheck(t, os.Rename(dir+"-temp", upper))
		signInCheck(t, Delete("test"))
		if _, err := os.Lstat(upper); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("case-folded account was not removed")
		}
	})
}

func TestDeleteStrandedLinkUnderLock(t *testing.T) {
	needLinks(t)
	home := configTestHome(t)
	dir := filepath.Join(home, "tokens", "accounts", "test")
	signInCheck(t, os.MkdirAll(dir, 0700))
	signInCheck(t, os.Symlink("missing", filepath.Join(dir, "agents")))
	before := deletionSnapshot(t, home)
	if !errors.Is(Delete("test"), ErrTokenFolderUnsafe) {
		t.Fatal("stranded link accepted")
	}
	lock := filepath.Join(home, configLockFile)
	if info, err := os.Lstat(lock); err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatal("stranded tree was checked before opening the settings lock")
	}
	after := deletionSnapshot(t, home)
	delete(after, lock)
	if !maps.Equal(before, after) {
		t.Fatal("refusal changed stranded home")
	}
}

func TestDeleteSecondListing(t *testing.T) {
	for _, change := range []string{"new-agent", "new-link", "blocked-file", "new-neighbour"} {
		t.Run(change, func(t *testing.T) {
			home := configTestHome(t)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			dir := filepath.Join(home, "tokens", "accounts", "test")
			signInCheck(t, writeAccountProvisionPrivateTestFile(dir+".token", []byte("legacy")))
			late, err := AgentTokenPath("test", "another", "late")
			signInCheck(t, err)
			err = deleteWithWrite("test", nil, func(cfg *Config) error {
				signInCheck(t, write(cfg))
				onDisk, err := Load()
				signInCheck(t, err)
				if _, bound := onDisk.Accounts["test"]; bound {
					t.Fatal("writer ran before the binding was removed")
				}
				switch change {
				case "new-agent":
					signInCheck(t, os.MkdirAll(filepath.Dir(late), 0700))
					signInCheck(t, os.WriteFile(late, []byte(signInAgent), 0600))
				case "blocked-file":
					path := filepath.Join(dir, "owner.token")
					signInCheck(t, os.Remove(path))
					signInCheck(t, os.MkdirAll(filepath.Join(path, "keep"), 0700))
				default:
					needLinks(t)
					if change == "new-link" {
						signInCheck(t, os.Symlink("missing", filepath.Join(dir, "agents")))
					} else {
						signInCheck(t, os.Symlink("loop", filepath.Join(filepath.Dir(dir), "loop")))
					}
				}
				return nil
			})
			if change == "new-link" || change == "blocked-file" {
				if err == nil || !strings.Contains(err.Error(), "binding was removed") || !strings.Contains(err.Error(), "token files may remain") || strings.Contains(err.Error(), "nothing was deleted") {
					t.Fatal("wrong warning after binding removal")
				}
				return
			}
			signInCheck(t, err)
			for _, path := range []string{late, dir + ".token", filepath.Join(dir, "owner.token"), dir} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("late or original credential tree survived")
				}
			}
		})
	}
}

// Exercise the lookup for a junction even on systems without reparse points.
func TestDeleteDirectoryModes(t *testing.T) {
	dir := t.TempDir()
	if ok, err := checkDirectoryMode(dir, os.ModeIrregular); !errors.Is(err, ErrTokenFolderUnsafe) || ok {
		t.Fatal("a non-directory entry resolving to a directory was skipped")
	}
	if ok, err := checkDirectoryMode(dir, os.ModeDir|os.ModeIrregular); err != nil || !ok {
		t.Fatal("a real directory with another reparse tag was refused")
	}
	if ok, err := checkDirectoryMode(filepath.Join(dir, "missing"), 0); err != nil || ok {
		t.Fatal("disappeared entry refused")
	}
}

func TestDeleteUnreadableNeighbour(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory modes do not stop this user")
	}
	for _, rel := range []string{"tokens/accounts", "tokens/accounts/other", "tokens/accounts/other/agents"} {
		t.Run(rel, func(t *testing.T) {
			home := configTestHome(t)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			signInCheck(t, os.MkdirAll(filepath.Join(home, "tokens", "accounts", "other", "agents"), 0700))
			before := deletionSnapshot(t, home)
			path := filepath.Join(home, rel)
			signInCheck(t, os.Chmod(path, 0))
			err := Delete("test")
			signInCheck(t, os.Chmod(path, 0700))
			if strings.HasSuffix(rel, "/agents") {
				signInCheck(t, err)
				return
			}
			if !errors.Is(err, ErrTokenFolderUnchecked) || !strings.Contains(err.Error(), filepath.Base(path)) ||
				!strings.Contains(err.Error(), "nothing was deleted") || !maps.Equal(before, deletionSnapshot(t, home)) {
				t.Fatal("inaccessible entry not named or home changed")
			}
		})
	}
}

func TestDeleteTokenAliases(t *testing.T) {
	for _, layout := range []string{"named-operator", "linked-operators", "linked-account", "unbound-uppercase", "bound-uppercase", "bound-alias", "agent-loop", "hidden"} {
		t.Run(layout, func(t *testing.T) {
			needLinks(t)
			home := configTestHome(t)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			accounts := filepath.Join(home, "tokens", "accounts")
			dir := filepath.Join(accounts, "test")
			other := filepath.Join(accounts, "other")
			operators := filepath.Join(other, "operators")
			switch layout {
			case "named-operator":
				signInCheck(t, os.MkdirAll(operators, 0700))
				signInCheck(t, os.Symlink("../../test/owner.token", filepath.Join(operators, "ci.token")))
			case "linked-operators":
				signInCheck(t, os.Mkdir(other, 0700))
				signInCheck(t, os.Symlink("../test", operators))
			case "linked-account":
				signInCheck(t, os.Mkdir(other, 0700))
				signInCheck(t, os.Rename(dir, operators))
				signInCheck(t, os.Symlink("other/operators", dir))
			case "unbound-uppercase", "bound-uppercase", "bound-alias":
				upper := filepath.Join(accounts, "OTHER")
				if layout != "unbound-uppercase" {
					signInCheck(t, Save("other", Account{ID: "acc_other"}, signInOperator))
					if _, err := os.Stat(upper); layout == "bound-uppercase" {
						if errors.Is(err, os.ErrNotExist) {
							t.Skip("filesystem distinguishes other from OTHER")
						}
						signInCheck(t, err)
					}
					signInCheck(t, os.Remove(filepath.Join(other, "owner.token")))
					signInCheck(t, os.Remove(other))
				}
				signInCheck(t, os.Mkdir(upper, 0700))
				signInCheck(t, os.Symlink("../test/owner.token", filepath.Join(upper, "owner.token")))
				// Give both names the same target even on a case-sensitive disk.
				if layout == "bound-alias" {
					if _, err := os.Stat(other); errors.Is(err, os.ErrNotExist) {
						signInCheck(t, os.Symlink("OTHER", other))
					}
				}
				// Either spelling can be the first neighbour examined.
				if layout != "unbound-uppercase" {
					checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, "token folder entry")
				} else {
					checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, `"OTHER"`)
				}
				return
			case "agent-loop":
				agents := filepath.Join(dir, "realms", "default", "agents")
				signInCheck(t, os.Symlink("loop.token", filepath.Join(agents, "loop.token")))
				checkDeleteRefusal(t, home, ErrTokenFolderUnchecked, "loop.token")
				return
			case "hidden":
				// Even with no files to compare the directory is shared.
				signInCheck(t, os.RemoveAll(filepath.Join(dir, "realms")))
				signInCheck(t, os.Remove(filepath.Join(dir, "owner.token")))
				signInCheck(t, os.Symlink("test", filepath.Join(accounts, ".hidden")))
				checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, `".hidden"`)
				return
			}
			checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, `"other"`)
		})
	}
}

func TestDeleteUnreadableOperators(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory modes do not prevent this user from listing files")
	}
	home := configTestHome(t)
	signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
	dir := filepath.Join(home, "tokens", "accounts", "other", "operators")
	signInCheck(t, os.MkdirAll(dir, 0700))
	signInCheck(t, os.Chmod(dir, 0))
	err := Delete("test")
	signInCheck(t, os.Chmod(dir, 0700))
	if err != nil || Available("test") != nil || AgentTokensLeft("test") {
		t.Fatal("unreadable operator directory blocked deletion")
	}
}

func TestDeleteUnsearchableNonAccount(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory modes do not prevent this user from searching")
	}
	home := configTestHome(t)
	signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
	dir := filepath.Join(home, "tokens", "accounts", "lost+found")
	signInCheck(t, os.Mkdir(dir, 0))
	err := Delete("test")
	signInCheck(t, os.Chmod(dir, 0700))
	if err != nil || Available("test") != nil || AgentTokensLeft("test") {
		t.Fatal("unsearchable non-account blocked deletion")
	}
}

func TestDeleteIfWaitsForSave(t *testing.T) {
	home := configTestHome(t)
	newAccount := signInTestAccount()
	synctest.Test(t, func(t *testing.T) {
		done := make(chan error, 1)
		step := func(stage string) error {
			if stage == "config" {
				// The files are published but the binding is not. Wait until
				// the deletion is blocked on the save's settings lock.
				go func() {
					done <- DeleteIf("test", func(current Account) bool { return current.ID == "acc_old" })
				}()
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("deletion bypassed the save's lock")
				default:
				}
			}
			return nil
		}
		signInCheck(t, saveLocalSignIn("test", newAccount, signInOperator, signInAgent, step))
		before := deletionSnapshot(t, home)
		if err := <-done; !errors.Is(err, ErrBindingChanged) {
			t.Fatal("deletion missed the newly published binding")
		}
		if !maps.Equal(before, deletionSnapshot(t, home)) {
			t.Fatal("refusal changed the new sign-in")
		}
	})
	signInCheckFiles(t, home, "test", newAccount, signInOperator, signInAgent)
}

func TestDeleteIfUnbound(t *testing.T) {
	home := configTestHome(t)
	signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
	signInCheck(t, os.Remove(filepath.Join(home, "config.json")))
	before := deletionSnapshot(t, home)
	err := DeleteIf("test", func(Account) bool {
		t.Error("compared a missing binding")
		return false
	})
	if !errors.Is(err, ErrBindingChanged) || !maps.Equal(before, deletionSnapshot(t, home)) {
		t.Fatal("conditional deletion did not preserve the unbound files")
	}
}

func TestDeleteLateFailure(t *testing.T) {
	for _, cause := range []string{"link", "listing", "regular", "removal"} {
		t.Run(cause, func(t *testing.T) {
			if cause == "link" {
				needLinks(t)
			}
			if (cause == "listing" || cause == "removal") && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("directory modes do not prevent this user from reading or deleting")
			}
			home := configTestHome(t)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			dir := filepath.Join(home, "tokens", "accounts", "test")
			agents := filepath.Join(dir, "realms", "default", "agents")
			err := deleteWithWrite("test", nil, func(cfg *Config) error {
				signInCheck(t, write(cfg))
				switch cause {
				case "link":
					return os.Symlink("missing", filepath.Join(dir, "agents"))
				case "regular":
					signInCheck(t, os.Rename(dir, dir+"-old"))
					return writeAccountProvisionPrivateTestFile(dir, []byte("unrelated"))
				case "listing":
					return os.Chmod(agents, 0)
				default:
					return os.Chmod(agents, 0500)
				}
			})
			if cause == "listing" || cause == "removal" {
				signInCheck(t, os.Chmod(agents, 0700))
			}
			const prefix = "the binding was removed but token files may remain: "
			if err == nil || !strings.HasPrefix(err.Error(), prefix) || strings.Contains(err.Error(), "nothing was deleted") {
				t.Fatal("missing or contradictory partial deletion warning")
			}
			switch cause {
			case "link":
				if err.Error() != prefix+"the token folder contains a link" {
					t.Fatal("late link not explained")
				}
			case "regular":
				if !strings.Contains(err.Error(), dir+" is a file") {
					t.Fatal("late file not identified")
				}
			default:
				var pathErr *os.PathError
				want := agents
				if cause == "removal" {
					want = filepath.Join(agents, "default.token")
				}
				if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Path != want || !strings.Contains(err.Error(), pathErr.Error()) {
					t.Fatal("missing path or underlying permission failure")
				}
			}
		})
	}
}
