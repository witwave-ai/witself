package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell/install"
)

func TestAccountCloseLocalChecks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links require a privilege")
	}
	for _, mode := range []string{"shared", "loop", "after-close"} {
		t.Run(mode, func(t *testing.T) {
			f := liSetup(t)
			liMust(t, local.Save("test", local.Account{ID: liAccount}, liOperator))
			other := filepath.Join(f.home, "tokens", "accounts", "other")
			switch mode {
			case "shared":
				liMust(t, os.Symlink("test", other))
			case "loop":
				liMust(t, os.Symlink("other", other))
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/accounts/"+liAccount+":close" {
					t.Error("unexpected close request")
				}
				if mode == "after-close" {
					if err := os.Symlink("test", other); err != nil {
						t.Error("could not arrange late refusal")
					}
				}
				_, _ = w.Write([]byte(`{"schema_version":"witself.v0","account_id":"` + liAccount + `","status":"closed"}`))
			}))
			defer server.Close()
			before := lcaTree(t, f.parent)
			_, msg, code := capturePlanCLI(t, func() int {
				return accountClose([]string{"--account", "test", "--endpoint", server.URL, "--yes"})
			})
			if code != 1 || strings.Contains(msg, liOperator) {
				t.Fatal("expected a value-free failure")
			}
			if mode == "after-close" {
				if requests.Load() != 1 || !strings.Contains(msg, "the account is closed") || !strings.Contains(msg, "witself account forget --account test --yes") {
					t.Fatal("missing local recovery after successful closure")
				}
				liMust(t, os.Remove(other))
			} else {
				reason := local.ErrTokenFolderUnsafe.Error()
				if mode == "loop" {
					reason = local.ErrTokenFolderUnchecked.Error()
				}
				if requests.Load() != 0 || !strings.Contains(msg, "the account was not closed") || !strings.Contains(msg, reason) {
					t.Fatal("close did not stop before the request with a reason")
				}
			}
			if !maps.Equal(before, lcaTree(t, f.parent)) {
				t.Fatal("close changed local files on refusal")
			}
		})
	}
}

func TestAccountForgetFixedPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links require a privilege, and no local sign-in is saved there")
	}
	for _, rel := range []string{"test.token", "test/owner.token", "test/realms/default/agents/default.token", "directory"} {
		t.Run(rel, func(t *testing.T) {
			f := liSetup(t)
			path := rel
			if rel == "directory" {
				path = "test/realms/default/agents/default.token"
			}
			file := liPrivateParents(t, f.parent, ".witself/tokens/accounts/"+path)
			if rel == "directory" {
				liMust(t, lcaPrivateDir(file))
			} else {
				liMust(t, os.Symlink("missing", file))
			}
			if !errors.Is(local.LocalSignInFree("test"), local.ErrNameTaken) {
				t.Fatal("fixture did not block sign-in")
			}
			_, msg, code := capturePlanCLI(t, func() int {
				return accountForget([]string{"--account", "test", "--yes"})
			})
			if rel == "directory" {
				if code != 1 || !strings.Contains(msg, "something under this name could not be removed") ||
					!strings.Contains(msg, filepath.Join(f.home, "tokens", "accounts", "test")) || !errors.Is(local.LocalSignInFree("test"), local.ErrNameTaken) {
					t.Fatal("forget did not report a remaining directory")
				}
				return
			}
			if _, err := os.Lstat(file); code != 0 || !errors.Is(err, os.ErrNotExist) || local.LocalSignInFree("test") != nil {
				t.Fatal("forget missed a dangling link")
			}
		})
	}
}

func TestLocalInstallSignInChanged(t *testing.T) {
	for _, change := range []string{"lost-binding", "email"} {
		t.Run(change, func(t *testing.T) {
			f := liSetup(t)
			save, status := f.a.save, f.a.status
			var saved map[string]string
			f.a.save = func(ctx context.Context, name string, account local.Account, op, agent string) error {
				liMust(t, save(ctx, name, account, op, agent))
				if change == "lost-binding" {
					liMust(t, os.Remove(filepath.Join(f.home, "config.json")))
				} else {
					liMust(t, local.SetEmail(name, "changed@example.invalid"))
				}
				dir := filepath.Join(f.home, "tokens", "accounts", name)
				for _, path := range []string{"owner.token", "realms/default/agents/default.token"} {
					if _, err := os.Lstat(filepath.Join(dir, path)); err != nil {
						t.Fatal("fixture lost a token")
					}
				}
				saved = lcaTree(t, f.parent)
				return nil
			}
			f.a.status = func(ctx context.Context, root string) (install.StatusResult, error) {
				if saved == nil {
					return status(ctx, root)
				}
				return install.StatusResult{}, install.StatusNotInstalled
			}
			got := f.call(t.Context(), t, "install", "test", 1)
			liExpect(t, got, localCellReceipt{Operation: "install", Outcome: "failed", Reason: "sign_in_not_cleared", InstallationID: liID, Message: liNotCleared})
			if !maps.Equal(saved, lcaTree(t, f.parent)) {
				t.Fatal("install changed a sign-in it could not confirm")
			}
		})
	}
}

func TestAccountForgetCopyFirst(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links require a privilege")
	}
	f := liSetup(t)
	liSave(t, "test")
	liSave(t, "other")
	dir := filepath.Join(f.home, "tokens", "accounts", "test")
	other := filepath.Join(filepath.Dir(dir), "other")
	liMust(t, os.RemoveAll(other))
	liMust(t, os.Symlink("test", other))
	forget := func() int { return accountForget([]string{"--account", "test", "--yes"}) }
	before := lcaTree(t, f.home)
	_, msg, code := capturePlanCLI(t, forget)
	if code != 1 || !strings.Contains(msg, `token folder entry "other"`) ||
		!strings.Contains(msg, "first replace its link with a real copy") || !maps.Equal(before, lcaTree(t, f.home)) {
		t.Fatal("shared directory refusal changed the home or omitted the copy instruction")
	}
	if target, err := os.Readlink(other); err != nil || target != "test" {
		t.Fatal("shared link changed")
	}
	// Copy the complete sign-in before replacing the link and retrying.
	copyDir := filepath.Join(f.parent, "copy")
	liMust(t, os.CopyFS(copyDir, os.DirFS(dir)))
	liMust(t, os.Remove(other))
	liMust(t, os.Rename(copyDir, other))
	copied := lcaTree(t, other)
	_, _, code = capturePlanCLI(t, forget)
	if code != 0 || local.LocalSignInFree("test") != nil || !maps.Equal(copied, lcaTree(t, other)) {
		t.Fatal("retry failed or changed the other account's copy")
	}
	if _, _, owner, err := local.Resolve("other"); err != nil || owner != liOperator || !local.AgentTokensLeft("other") {
		t.Fatal("other sign-in no longer usable")
	}
}

func TestAccountForgetFile(t *testing.T) {
	for _, kind := range []string{"bound", "unbound", "linked"} {
		t.Run(kind, func(t *testing.T) {
			f := liSetup(t)
			dir := filepath.Join(f.home, "tokens", "accounts", "test")
			if kind == "bound" {
				liMust(t, local.Save("test", local.Account{ID: liAccount}, liOperator))
				liMust(t, os.RemoveAll(dir))
			}
			liMust(t, os.MkdirAll(filepath.Dir(dir), 0700))
			want := dir + " is a file, not a directory; nothing was deleted"
			if kind == "linked" {
				if runtime.GOOS == "windows" {
					t.Skip("symbolic links require a privilege")
				}
				liMust(t, os.WriteFile(dir+"-file", []byte("unrelated"), 0600))
				liMust(t, os.Symlink("test-file", dir))
				want = local.ErrTokenFolderUnsafe.Error()
			} else {
				liMust(t, os.WriteFile(dir, []byte("unrelated"), 0600))
				if kind == "unbound" {
					want = `no local account named "test"`
				}
			}
			before := lcaTree(t, f.home)
			_, msg, code := capturePlanCLI(t, func() int { return accountForget([]string{"--account", "test", "--yes"}) })
			after := lcaTree(t, f.home)
			lock := filepath.Join(f.home, "config.lock")
			if _, existed := before[lock]; !existed {
				if info, err := os.Lstat(lock); err == nil && info.Mode().IsRegular() && info.Size() == 0 {
					delete(after, lock)
				}
			}
			if code != 1 || msg != "witself: "+want+"\n" || !maps.Equal(before, after) {
				t.Fatal("wrong file refusal or home changed")
			}
			if kind == "linked" {
				if target, err := os.Readlink(dir); err != nil || target != "test-file" {
					t.Fatal("file link changed")
				}
			}
		})
	}
}

func TestAccountForgetRemovalCause(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory modes do not prevent this user from deleting")
	}
	f := liSetup(t)
	liSave(t, "test")
	path := filepath.Join(f.home, "tokens", "accounts", "test", "realms", "default", "agents", "default.token")
	liMust(t, os.Chmod(filepath.Dir(path), 0500))
	_, msg, code := capturePlanCLI(t, func() int { return accountForget([]string{"--account", "test", "--yes"}) })
	liMust(t, os.Chmod(filepath.Dir(path), 0700))
	if code != 1 || !strings.Contains(msg, path) || !strings.Contains(msg, "permission denied") || strings.Contains(msg, "nothing was deleted") {
		t.Fatal("forget lost the partial deletion cause")
	}
}

func TestLocalDeleteRechecksBinding(t *testing.T) {
	for _, verb := range []string{"install", "remove"} {
		for _, change := range []string{"email", "replacement"} {
			t.Run(verb+"/"+change, func(t *testing.T) {
				f := liSetup(t)
				if verb == "install" {
					status := f.a.status
					f.a.status = func(ctx context.Context, root string) (install.StatusResult, error) {
						if local.AgentTokensLeft("test") {
							return install.StatusResult{}, install.StatusNotInstalled
						}
						return status(ctx, root)
					}
				} else {
					liSave(t, "test")
				}
				// Replace the binding between the command's last load and
				// the adapter acquiring the settings lock.
				deleteIf := f.a.deleteIf
				var before map[string]string
				f.a.deleteIf = func(name string, same func(local.Account) bool) error {
					if change == "email" {
						liMust(t, local.SetEmail(name, "changed@example.invalid"))
					} else {
						liMust(t, local.Delete(name))
						liMust(t, local.Save(name, local.Account{ID: "acc_other"}, liOperator))
					}
					before = lcaTree(t, f.home)
					return deleteIf(name, same)
				}
				if verb == "remove" {
					liExpect(t, f.call(t.Context(), t, verb, "test", 0), localCellReceipt{Operation: verb, Outcome: "succeeded", SignIn: "kept", Message: liKept})
				} else {
					want := localCellReceipt{Operation: verb, Outcome: "failed", InstallationID: liID, Reason: "sign_in_not_cleared", Message: liNotCleared}
					if change == "replacement" {
						want.Reason, want.Message = "failed", "The installation was removed while this command ran, so its sign-in was deleted again."
					}
					liExpect(t, f.call(t.Context(), t, verb, "test", 1), want)
				}
				if !maps.Equal(before, lcaTree(t, f.home)) {
					t.Fatal("changed binding or its files were removed")
				}
			})
		}
	}
}

func TestAccountCleanupJournal(t *testing.T) {
	for _, verb := range []string{"forget", "close"} {
		for _, variant := range []string{"matching", "other", "unbound", "pending", "invalid", "absent", "shared"} {
			t.Run(verb+"/"+variant, func(t *testing.T) {
				home := privateAccountCreateTestHome(t)
				t.Setenv("DSH_HOME", t.TempDir())
				path, err := local.AccountProvisionJournalPath("test")
				liMust(t, err)
				if variant != "absent" {
					record, _, err := local.BeginAccountProvisionJournal("test", strings.Repeat("a", 64))
					liMust(t, err)
					id := liAccount
					if variant == "other" {
						id = "acc_bbcdefghijklmnop"
					}
					if variant != "pending" {
						liMust(t, local.SaveAccountProvisionCredential("test", record.RequestFingerprint, record.ProvisionID, id, liOperator))
					}
				}
				account := local.Account{ID: liAccount}
				if variant == "other" || variant == "pending" || variant == "absent" {
					liMust(t, local.Save("test", account, liOperator))
				} else {
					liMust(t, local.SaveProvisionedAccountDurable("test", account, liOperator))
				}
				dir := filepath.Join(home, "tokens", "accounts", "test")
				switch variant {
				case "unbound":
					if verb == "forget" {
						liMust(t, os.Remove(filepath.Join(home, "config.json")))
					}
				case "invalid":
					liMust(t, os.WriteFile(path, []byte("{"), 0600))
				case "absent":
					if runtime.GOOS == "windows" {
						t.Skip("the non-private home fixture requires POSIX modes")
					}
					liMust(t, os.Chmod(home, 0755))
				case "shared":
					if runtime.GOOS == "windows" {
						t.Skip("symbolic links require a privilege")
					}
					ops := filepath.Join(filepath.Dir(dir), "other", "operators")
					liMust(t, os.MkdirAll(ops, 0700))
					liMust(t, os.Symlink("../../test/owner.token", filepath.Join(ops, "ci.token")))
				}
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					requests.Add(1)
					if variant == "unbound" {
						if err := local.Delete("test"); err != nil {
							t.Error("could not remove binding during request")
						}
					}
					_, _ = w.Write([]byte(`{"schema_version":"witself.v0","account_id":"` + liAccount + `","status":"closed"}`))
				}))
				defer server.Close()
				before := lcaTree(t, home)
				_, msg, code := capturePlanCLI(t, func() int {
					args := []string{"--account", "test", "--yes"}
					if verb == "close" {
						return accountClose(append(args, "--endpoint", server.URL))
					}
					return accountForget(args)
				})
				var wantRequests int32
				if verb == "close" && variant != "shared" {
					wantRequests = 1
				}
				if requests.Load() != wantRequests || strings.Contains(msg, liOperator) {
					t.Fatal("unexpected request count or credential in diagnostic")
				}
				after := lcaTree(t, home)
				if variant == "shared" {
					target, err := os.Readlink(filepath.Join(filepath.Dir(dir), "other", "operators", "ci.token"))
					if code != 1 || !strings.Contains(msg, `token folder entry "other"`) || !maps.Equal(before, after) || err != nil || target != "../../test/owner.token" {
						t.Fatal("shared operator refusal did not preserve the home")
					}
					return
				}
				if variant == "invalid" {
					if code != 1 || !strings.Contains(msg, "cannot read sign-up journal "+path) || !maps.Equal(before, after) {
						t.Fatal("unreadable journal changed the home or omitted the file or exit status")
					}
					return
				}
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) || local.Available("test") != nil {
					t.Fatal("binding or ordinary sign-in survived")
				}
				if code != 0 {
					t.Fatal("unexpected cleanup failure")
				}
				if variant == "matching" || variant == "absent" || variant == "unbound" && verb == "close" {
					if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("journal survived successful deletion")
					}
				} else if before[path] == "" || after[path] != before[path] {
					t.Fatal("unrelated, unbound or incomplete journal changed")
				}
				if variant == "unbound" && verb == "forget" && (!strings.Contains(msg, path) || !strings.Contains(msg, "account create")) {
					t.Fatal("missing instructions to resume the unbound sign-up")
				}
			})
		}
	}
}
