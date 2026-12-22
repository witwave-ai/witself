package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/witwave-ai/witself/internal/local"
)

func signupForCleanup(t *testing.T, completed, saved bool) (home, path string) {
	t.Helper()
	home = privateAccountCreateTestHome(t)
	record, _, err := local.BeginAccountProvisionJournal("test", strings.Repeat("a", 64))
	liMust(t, err)
	if completed {
		liMust(t, local.SaveAccountProvisionCredential("test", record.RequestFingerprint, record.ProvisionID, liAccount, liOperator))
	}
	if saved {
		liMust(t, local.SaveProvisionedAccountDurable("test", local.Account{ID: liAccount}, liOperator))
	}
	path, err = local.AccountProvisionJournalPath("test")
	liMust(t, err)
	return home, path
}

func forgetTestAccount() int {
	return accountForget([]string{"--account", "test", "--yes"})
}

func TestForgetJournalAfterDeletion(t *testing.T) {
	for _, variant := range []string{"partial", "unreadable", "refused"} {
		t.Run(variant, func(t *testing.T) {
			home, path := signupForCleanup(t, true, true)
			blocked := filepath.Join(home, "tokens", "accounts", "test.token")
			switch variant {
			case "partial":
				liMust(t, os.MkdirAll(filepath.Join(blocked, "keep"), 0700))
			case "unreadable":
				liMust(t, os.WriteFile(path, []byte("{"), 0600))
			case "refused":
				// A check failure after the comparison must not discard the journal.
				liMust(t, os.Link(filepath.Join(home, "tokens", "accounts", "test", "owner.token"),
					filepath.Join(home, "tokens", "accounts", "other.token")))
			}
			before := lcaTree(t, home)
			_, msg, code := capturePlanCLI(t, forgetTestAccount)
			if code != 1 || strings.Contains(msg, liOperator) {
				t.Fatal("expected a value-free failure")
			}
			after := lcaTree(t, home)
			if variant == "refused" {
				if !strings.Contains(msg, "nothing was deleted") || !maps.Equal(before, after) {
					t.Fatal("a failed pre-check changed the home")
				}
				return
			}
			if variant == "unreadable" {
				if !maps.Equal(before, after) || !strings.Contains(msg, "cannot read sign-up journal "+path) ||
					!strings.Contains(msg, "Check that file") || strings.Contains(msg, "already removed") {
					t.Fatal("unreadable journal changed the home or omitted recovery advice")
				}
				return
			}
			cfg, err := local.Load()
			liMust(t, err)
			if _, bound := cfg.Accounts["test"]; bound {
				t.Fatal("expected the binding to be gone")
			}
			if after[path] != "" || !strings.Contains(msg, blocked) || !strings.Contains(msg, "binding was removed") {
				t.Fatal("partial deletion left the journal or lost the failure")
			}
		})
	}
}

func TestForgetPendingSignup(t *testing.T) {
	for _, stage := range []string{"begun", "credential", "different-owner", "agent-only"} {
		t.Run(stage, func(t *testing.T) {
			home, path := signupForCleanup(t, stage != "begun", false)
			want := 1
			switch stage {
			case "different-owner", "agent-only":
				liSave(t, "test")
				liMust(t, os.Remove(filepath.Join(home, "config.json")))
				owner, err := local.TokenPath("test")
				liMust(t, err)
				if stage == "different-owner" {
					liMust(t, os.WriteFile(owner, []byte(accountCreateTestOperatorToken), 0600))
				} else {
					liMust(t, os.Remove(owner))
				}
				want = 0
			}
			before := lcaTree(t, home)
			_, msg, code := capturePlanCLI(t, forgetTestAccount)
			after := lcaTree(t, home)
			if code != want || !strings.Contains(msg, path) || !strings.Contains(msg, "Run the same `witself account create` again to finish it") ||
				strings.Contains(msg, liOperator) || before[path] != after[path] {
				t.Fatal("unproved signup was lost or its resume instructions were missing")
			}
			if want == 1 && !maps.Equal(before, after) {
				t.Fatal("a journal-only refusal changed the home")
			}
		})
	}
}

func TestCloseCleansJournalWhenKept(t *testing.T) {
	for _, change := range []string{"rebound", "lock-failed"} {
		t.Run(change, func(t *testing.T) {
			home, path := signupForCleanup(t, true, true)
			var kept map[string]string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				var err error
				if change == "rebound" {
					if err = local.Delete("test"); err == nil {
						err = local.Save("test", local.Account{ID: "acc_other"}, liOperator)
					}
				} else {
					lock := filepath.Join(home, "config.lock")
					if err = os.Remove(lock); err == nil {
						err = os.Mkdir(lock, 0700)
					}
				}
				if err != nil {
					t.Error("could not change binding during closure")
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				kept = lcaTree(t, home)
				delete(kept, path)
				_, _ = w.Write([]byte(`{"schema_version":"witself.v0","account_id":"` + liAccount + `","status":"closed"}`))
			}))
			defer server.Close()
			_, msg, code := capturePlanCLI(t, func() int {
				return accountClose([]string{"--account", "test", "--endpoint", server.URL, "--yes"})
			})
			server.Close()
			want := 0
			if change == "lock-failed" {
				want = 1
			}
			if code != want || strings.Contains(msg, liOperator) || !maps.Equal(kept, lcaTree(t, home)) {
				t.Fatal("close must remove only the closed account's journal")
			}
		})
	}
}

func TestForgetWaitsForRebind(t *testing.T) {
	for _, change := range []string{"email", "route", "unbound", "interrupted-forget"} {
		t.Run(change, func(t *testing.T) {
			home, journal := signupForCleanup(t, true, true)
			config := filepath.Join(home, "config.json")
			if change == "unbound" {
				liMust(t, os.Remove(config))
			}
			lock, err := os.OpenFile(filepath.Join(home, "config.lock"), os.O_RDWR, 0600)
			liMust(t, err)
			defer func() { _ = lock.Close() }()
			locked, err := tryIntegrationOperationLock(lock)
			liMust(t, err)
			if !locked {
				t.Fatal("settings lock was already held")
			}
			var before map[string]string
			_, msg, code := capturePlanCLI(t, func() int {
				var status int
				synctest.Test(t, func(t *testing.T) {
					done := make(chan int, 1)
					go func() { done <- forgetTestAccount() }()
					// The next settings writer is now waiting on our lock.
					synctest.Wait()
					select {
					case <-done:
						t.Fatal("forget did not wait for the settings lock")
					default:
					}
					next := local.Account{ID: liAccount}
					switch change {
					case "email":
						next.Email = "new@example.invalid"
					case "route":
						next.Route = &local.Route{Kind: "local", Endpoint: liEndpoint}
					}
					if change == "interrupted-forget" {
						liMust(t, os.Remove(config))
					} else {
						raw, err := json.Marshal(local.Config{Accounts: map[string]local.Account{"test": next}})
						liMust(t, err)
						liMust(t, os.WriteFile(config, raw, 0600))
					}
					liMust(t, unlockIntegrationOperationLock(lock))
					// Only after we block can the retry timer advance. Read
					// the lock file after release for Windows byte locks.
					before = forgetTree(t, home)
					status = <-done
				})
				return status
			})
			if change == "interrupted-forget" {
				if code != 1 || before[journal] == "" || !maps.Equal(before, forgetTree(t, home)) ||
					!strings.Contains(msg, "changed meanwhile and was kept") {
					t.Fatal("forget did not refuse unchanged after the binding disappeared under the lock")
				}
				return
			}
			if code != 1 || !strings.Contains(msg, "changed meanwhile and was kept") || !maps.Equal(before, forgetTree(t, home)) {
				t.Fatal("forget did not keep the replacement untouched")
			}
		})
	}
}

// forgetTree is lcaTree for a tree whose lock files another goroutine may
// hold: on Windows a held byte-range lock refuses reads, so a lock file is
// recorded by its mode and size only.
func forgetTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	if filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		var info fs.FileInfo
		if err == nil {
			info, err = entry.Info()
		}
		if err == nil {
			var data []byte
			switch {
			case entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".lock"):
				data = []byte(strconv.FormatInt(info.Size(), 10))
			case entry.Type().IsRegular():
				data, err = os.ReadFile(path)
			}
			tree[path] = info.Mode().String() + string(data)
		}
		return err
	}) != nil {
		t.Fatal("cannot snapshot the account tree")
	}
	return tree
}

func TestForgetFinalRebind(t *testing.T) {
	home := privateAccountCreateTestHome(t)
	liSave(t, "test")
	before := lcaTree(t, home)
	_, msg, code := capturePlanCLI(t, func() int { return finishAccountForget("test") })
	if code != 1 || !strings.Contains(msg, "bound again by another command and was kept") ||
		strings.Contains(msg, home) || strings.Contains(msg, "Check ") || !maps.Equal(before, lcaTree(t, home)) {
		t.Fatal("a final rebind was reported as a leftover folder or changed")
	}
}

func TestCleanupJournalLocationError(t *testing.T) {
	home := privateAccountCreateTestHome(t)
	before := lcaTree(t, home)
	err := local.RemoveClosedAccountJournal("invalid.name", liAccount)
	if !errors.Is(err, local.ErrAccountProvisionJournalInvalid) || !strings.Contains(err.Error(), "invalid.name.json") ||
		!maps.Equal(before, lcaTree(t, home)) {
		t.Fatal("unexpected journal location error was swallowed or changed the home")
	}
}

func TestCleanupJournalWindowsHome(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows extended-length path handling")
	}
	for _, verb := range []string{"forget", "close"} {
		t.Run(verb, func(t *testing.T) {
			home := privateAccountCreateTestHome(t)
			liMust(t, local.Save("test", local.Account{ID: liAccount}, liOperator))
			// Same real directory, using a spelling refused for sign-up.
			t.Setenv("WITSELF_HOME", `\\?\`+home)
			if _, err := local.AccountProvisionJournalPath("test"); !errors.Is(err, local.ErrAccountProvisionJournalUnsafe) {
				t.Fatal("fixture must reach the Windows journal location refusal")
			}
			before := lcaTree(t, home)
			_, msg, code := capturePlanCLI(t, func() int {
				return accountCreate([]string{"--email", "test@example.invalid", "--name", "test"})
			})
			if code != 1 || !strings.Contains(msg, local.ErrAccountProvisionJournalUnsafe.Error()) || !maps.Equal(before, lcaTree(t, home)) {
				t.Fatal("creation did not refuse this home unchanged")
			}
			_, _, code = capturePlanCLI(t, func() int {
				if verb == "forget" {
					return forgetTestAccount()
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(`{"schema_version":"witself.v0","account_id":"` + liAccount + `","status":"closed"}`))
				}))
				defer server.Close()
				return accountClose([]string{"--account", "test", "--endpoint", server.URL, "--yes"})
			})
			if code != 0 || local.Available("test") != nil {
				t.Fatal("a home that cannot hold a journal blocked deletion")
			}
		})
	}
}

func TestForgetPendingPreview(t *testing.T) {
	home, path := signupForCleanup(t, true, true)
	liMust(t, os.Remove(filepath.Join(home, "config.json")))
	before := lcaTree(t, home)
	_, msg, code := capturePlanCLI(t, func() int { return accountForget([]string{"--account", "test"}) })
	if code != 2 || !strings.Contains(msg, path) || !strings.Contains(msg, "account create") ||
		!maps.Equal(before, lcaTree(t, home)) {
		t.Fatal("unconfirmed forget lost the resume hint or changed the home")
	}
}
