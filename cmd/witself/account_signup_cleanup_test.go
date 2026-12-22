package main

import (
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
)

func TestForgetInterruptedSignupResumes(t *testing.T) {
	home := privateAccountCreateTestHome(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("resuming the saved account made a remote request")
		w.WriteHeader(http.StatusConflict)
	}))
	defer server.Close()
	const email = "owner@example.com"
	fingerprint, err := client.AccountCreateRequestFingerprint(server.URL, "default", email, "", "Owner Display", "", "")
	liMust(t, err)
	record, _, err := local.BeginAccountProvisionJournal("default", fingerprint)
	liMust(t, err)
	liMust(t, local.SaveAccountProvisionCredential("default", fingerprint, record.ProvisionID, accountCreateTestAccountID, accountCreateTestOperatorToken))
	acct := local.Account{ID: accountCreateTestAccountID, Email: email}
	liMust(t, local.SaveProvisionedAccountDurable("default", acct, accountCreateTestOperatorToken))
	// Reproduce the gap between owner publication and the first binding.
	liMust(t, os.Remove(filepath.Join(home, "config.json")))
	path, err := local.AccountProvisionJournalPath("default")
	liMust(t, err)
	before := lcaTree(t, home)
	_, msg, code := capturePlanCLI(t, func() int {
		return accountForget([]string{"--account", "default", "--yes"})
	})
	if code != 0 || before[path] == "" || before[path] != lcaTree(t, home)[path] ||
		!strings.Contains(msg, path) || !strings.Contains(msg, "witself account create") || strings.Contains(msg, accountCreateTestOperatorToken) {
		t.Fatal("forget lost the interrupted sign-up or its recovery instructions")
	}
	liMust(t, local.Available("default"))
	_, _, code = capturePlanCLI(t, func() int { return accountCreate(accountCreateTestArgs(server.URL, "")) })
	_, saved, owner, err := local.Resolve("default")
	if code != 0 || err != nil || saved != acct || owner != accountCreateTestOperatorToken {
		t.Fatal("create did not recover the original account and credential")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("completed sign-up was not retired")
	}
}

func TestCloseBeforeLocalDeletion(t *testing.T) {
	for _, result := range []string{"closed", "refused"} {
		t.Run(result, func(t *testing.T) {
			home, path := signupForCleanup(t, true, true)
			want := lcaTree(t, home)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := os.Lstat(path); err != nil {
					t.Error("sign-up removed before confirmation")
				}
				if result == "refused" {
					w.WriteHeader(http.StatusConflict)
					return
				}
				_, _ = w.Write([]byte(`{"schema_version":"witself.v0","account_id":"` + liAccount + `","status":"closed"}`))
			}))
			defer server.Close()
			var reached bool
			stop := func(_ string, _ func(local.Account) bool) error {
				reached = true
				delete(want, path)
				if !maps.Equal(want, lcaTree(t, home)) {
					t.Error("closed sign-up survived until local deletion or another file changed")
				}
				return local.ErrSettingsLock
			}
			_, msg, code := capturePlanCLI(t, func() int {
				return accountCloseWithDelete([]string{"--account", "test", "--endpoint", server.URL, "--yes"}, stop)
			})
			if code != 1 || reached != (result == "closed") || !maps.Equal(want, lcaTree(t, home)) || strings.Contains(msg, liOperator) {
				t.Fatal("wrong close boundary or unexpected local change")
			}
		})
	}
}

func TestCloseSettingsLockAdvice(t *testing.T) {
	for _, kind := range []string{"held", "directory"} {
		t.Run(kind, func(t *testing.T) {
			home, path := signupForCleanup(t, true, true)
			lock := filepath.Join(home, "config.lock")
			want := lcaTree(t, home)
			delete(want, path)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"schema_version":"witself.v0","account_id":"` + liAccount + `","status":"closed"}`))
			}))
			defer server.Close()
			block := func(name string, same func(local.Account) bool) error {
				if kind == "directory" {
					liMust(t, os.Remove(lock))
					liMust(t, os.Mkdir(lock, 0700))
					want[lock] = lcaTree(t, home)[lock]
					return local.DeleteIf(name, same)
				}
				file, err := os.OpenFile(lock, os.O_RDWR, 0600)
				liMust(t, err)
				defer func() { _ = file.Close() }()
				held, err := tryIntegrationOperationLock(file)
				liMust(t, err)
				if !held {
					t.Error("settings lock was already held")
				}
				synctest.Test(t, func(*testing.T) { err = local.DeleteIf(name, same) })
				liMust(t, unlockIntegrationOperationLock(file))
				return err
			}
			_, msg, code := capturePlanCLI(t, func() int {
				return accountCloseWithDelete([]string{"--account", "test", "--endpoint", server.URL, "--yes"}, block)
			})
			if code != 1 || !strings.Contains(msg, "witself account forget --account test --yes") ||
				strings.Contains(strings.ToLower(msg), "try again") || strings.Contains(msg, "remove that file") || strings.Contains(msg, liOperator) {
				t.Fatal("confirmed closure should give only the forget instruction")
			}
			if !maps.Equal(want, lcaTree(t, home)) {
				t.Fatal("only the closed sign-up should have been removed")
			}
		})
	}
}

func TestCleanupJournalWindowsDriveRecord(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows extended-length and drive-letter paths to the same folder")
	}
	for _, verb := range []string{"forget", "close", "unbound"} {
		t.Run(verb, func(t *testing.T) {
			home, path := signupForCleanup(t, true, true)
			if verb == "unbound" {
				liMust(t, os.Remove(filepath.Join(home, "config.json")))
			}
			t.Setenv("WITSELF_HOME", `\\?\`+home)
			if _, err := local.AccountProvisionJournalPath("test"); !errors.Is(err, local.ErrAccountProvisionJournalUnsafe) {
				t.Fatal("expected the extended spelling to be refused for sign-up")
			}
			before := lcaTree(t, home)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				t.Error("close reached the server with an inaccessible sign-up")
				w.WriteHeader(http.StatusConflict)
			}))
			defer server.Close()
			_, msg, code := capturePlanCLI(t, func() int {
				if verb == "close" {
					return accountClose([]string{"--account", "test", "--endpoint", server.URL, "--yes"})
				}
				return forgetTestAccount()
			})
			if code != 1 || before[path] == "" || !strings.Contains(msg, path) || strings.Contains(msg, liOperator) ||
				!maps.Equal(before, lcaTree(t, home)) || verb == "unbound" && !strings.Contains(msg, "account create") {
				t.Fatal("drive-letter record hidden, changed, or missing recovery instructions")
			}
		})
	}
}

func TestCloseChangedEmail(t *testing.T) {
	home, path := signupForCleanup(t, true, true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"schema_version":"witself.v0","account_id":"` + liAccount + `","status":"closed"}`))
	}))
	defer server.Close()
	var before map[string]string
	cleanup := func(name string, same func(local.Account) bool) error {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("closed sign-up still present at the binding check")
		}
		liMust(t, local.SetEmail(name, "changed@example.invalid"))
		before = lcaTree(t, home)
		return local.DeleteIf(name, same)
	}
	_, msg, code := capturePlanCLI(t, func() int {
		return accountCloseWithDelete([]string{"--account", "test", "--endpoint", server.URL, "--yes"}, cleanup)
	})
	if code != 0 || !strings.Contains(msg, "changed meanwhile and was kept") || !maps.Equal(before, lcaTree(t, home)) {
		t.Fatal("close did not keep the changed binding and its files")
	}
}

func TestCloseRestoredSignup(t *testing.T) {
	for _, result := range []string{"refused", "closed"} {
		t.Run(result, func(t *testing.T) {
			home, path := signupForCleanup(t, true, true)
			lock := filepath.Join(filepath.Dir(path), ".lock")
			liMust(t, os.Remove(lock))
			before := lcaTree(t, home)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
					t.Error("close created the journal lock before the server replied")
				}
				if result == "refused" {
					w.WriteHeader(http.StatusConflict)
					return
				}
				_, _ = w.Write([]byte(`{"schema_version":"witself.v0","account_id":"` + liAccount + `","status":"closed"}`))
			}))
			defer server.Close()
			_, msg, code := capturePlanCLI(t, func() int {
				return accountClose([]string{"--account", "test", "--endpoint", server.URL, "--yes"})
			})
			after := lcaTree(t, home)
			if result == "refused" {
				if code != 1 || !maps.Equal(before, after) {
					t.Fatal("server refusal changed the restored home")
				}
				return
			}
			if code != 0 || after[path] != "" || after[lock] == "" || local.Available("test") != nil || strings.Contains(msg, liOperator) {
				t.Fatal("confirmed close failed to clean up a restored sign-up")
			}
		})
	}
}
