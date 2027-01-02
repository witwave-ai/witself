package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
)

func TestAccountCreateConcurrentCleanup(t *testing.T) {
	for _, mode := range []string{"fresh", "resume"} {
		for _, action := range []string{"cleanup", "forget", "new-record"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				home := privateAccountCreateTestHome(t)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if mode == "resume" {
						t.Error("resuming a saved credential contacted the server")
					}
					switch r.URL.Path {
					case "/v1/accounts":
						var body struct {
							ProvisionID string `json:"provision_id"`
							Email       string `json:"email"`
						}
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							t.Error("could not decode signup")
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						writeAccountCreateTestResponse(w, "http://"+r.Host, body.ProvisionID, body.Email, 1)
					case "/v1/auth/bootstrap":
						writeAccountCreateBootstrapResponse(w)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer server.Close()
				fingerprint, err := client.AccountCreateRequestFingerprint(server.URL, "default", "owner@example.com", "invite-private", "Owner Display", "", "")
				liMust(t, err)
				if mode == "resume" {
					record, _, err := local.BeginAccountProvisionJournal("default", fingerprint)
					liMust(t, err)
					liMust(t, local.SaveAccountProvisionCredential("default", fingerprint, record.ProvisionID, accountCreateTestAccountID, accountCreateTestOperatorToken))
				}
				// Interleave the other command exactly after the durable save.
				var intervened bool
				save := func(name string, acct local.Account, operator string) error {
					if err := local.SaveProvisionedAccountDurable(name, acct, operator); err != nil {
						return err
					}
					if action == "cleanup" {
						record, err := local.ReadAccountProvisionJournal(name)
						if err != nil {
							return err
						}
						if err := local.DeleteAccountProvisionJournal(name, fingerprint, record.ProvisionID, acct.ID, operator); err != nil {
							return err
						}
					} else {
						if accountForget([]string{"--account", name, "--yes"}) != 0 {
							return errors.New("forget failed")
						}
						if action == "new-record" {
							if _, _, err := local.BeginAccountProvisionJournal(name, fingerprint); err != nil {
								return err
							}
						}
					}
					intervened = true
					return nil
				}
				out := filepath.Join(home, "export")
				args := append(accountCreateTestArgs(server.URL, "invite-private"), "--out", out)
				stdout, msg, code := capturePlanCLI(t, func() int {
					return accountCreateWithSave(t.Context(), args, save)
				})
				if !intervened || stdout != "" || strings.Contains(msg, accountCreateTestOperatorToken) {
					t.Fatal("save or concurrent command failed, or credential leaked")
				}
				raw, err := os.ReadFile(out)
				if action == "new-record" {
					if code != 1 || !strings.Contains(msg, "pending signup cleanup failed") || !errors.Is(err, os.ErrNotExist) {
						t.Fatal("cleanup accepted a different signup")
					}
					if record, err := local.ReadAccountProvisionJournal("default"); err != nil || record.AccountID != "" {
						t.Fatal("lost the new signup")
					}
					return
				}
				if err != nil || string(raw) != accountCreateTestOperatorToken+"\n" || strings.Contains(msg, "cleanup failed") {
					t.Fatal("an already cleaned signup must still write --out")
				}
				if action == "forget" {
					if code != 1 || !strings.Contains(msg, "account "+accountCreateTestAccountID+" was created and forgotten meanwhile") || strings.Contains(msg, "next:") {
						t.Fatal("create did not identify the forgotten account and stop")
					}
					liMust(t, local.Available("default"))
				} else if code != 0 || !strings.Contains(msg, "account status") {
					t.Fatal("concurrent cleanup without forget should succeed")
				}
			})
		}
	}
}

// The folder of the output is there when the command checks it, and goes away
// with the save.
func TestAccountCreateOutputFailure(t *testing.T) {
	for _, forgotten := range []bool{false, true} {
		t.Run(fmt.Sprintf("forgotten=%t", forgotten), func(t *testing.T) {
			s := newTokenOutputServer(t)
			dir := t.TempDir()
			save := func(name string, acct local.Account, operator string) error {
				liMust(t, os.Remove(dir))
				err := local.SaveProvisionedAccountDurable(name, acct, operator)
				if err == nil && forgotten && accountForget([]string{"--account", name, "--yes"}) != 0 {
					err = errors.New("forget failed")
				}
				return err
			}
			out := filepath.Join(dir, "out")
			args := append(accountCreateTestArgs(s.url, "invite-private"), "--out", out)
			stdout, stderr, code := capturePlanCLI(t, func() int { return accountCreateWithSave(t.Context(), args, save) })
			saved, err := local.TokenPath("default")
			liMust(t, err)
			wantOut, wantEnd := "", "\n    the account is saved as \"default\" and its token is in "+saved+"\n"
			if forgotten {
				wantOut, wantEnd = accountCreateTestOperatorToken+"\n", " — printing the token once instead:\n"
			} else {
				assertAccountCreateSaved(t, s.home)
			}
			if code != 1 || stdout != wantOut || strings.Contains(stderr, accountCreateTestOperatorToken) {
				t.Errorf("exit %d and stdout of %d bytes", code, len(stdout))
			}
			if !strings.Contains(stderr, "witself: writing "+out+": ") || !strings.HasSuffix(stderr, wantEnd) {
				t.Errorf("unexpected messages:\n%s", stderr)
			}
		})
	}
}

// The removal of the record does not look at the binding. So what save does
// here ahead of it leaves the same disk as a command that comes right after it.
func TestAccountCreateOutputFailureAccountGone(t *testing.T) {
	for _, tc := range []struct{ name, account, token string }{
		{"forgotten", "", ""},
		{"other-account", "acc_other", savedTestToken},
		{"other-binding", "acc_other", accountCreateTestOperatorToken},
		{"other-token", accountCreateTestAccountID, savedTestToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTokenOutputServer(t)
			dir := t.TempDir()
			save := func(name string, acct local.Account, operator string) error {
				liMust(t, os.Remove(dir))
				liMust(t, local.SaveProvisionedAccountDurable(name, acct, operator))
				liMust(t, local.Delete(name))
				if tc.account != "" {
					liMust(t, local.Save(name, local.Account{ID: tc.account}, tc.token))
				}
				return nil
			}
			out := filepath.Join(dir, "out")
			args := append(accountCreateTestArgs(s.url, "invite-private"), "--out", out)
			stdout, stderr, code := capturePlanCLI(t, func() int { return accountCreateWithSave(t.Context(), args, save) })
			if code != 1 || stdout != accountCreateTestOperatorToken+"\n" {
				t.Errorf("exit %d and stdout of %d bytes, want exit 1 and the own token once", code, len(stdout))
			}
			if strings.Contains(stderr, accountCreateTestOperatorToken) || strings.Contains(stderr, savedTestToken) ||
				strings.Contains(stderr, "the account is saved as") || !strings.HasSuffix(stderr, " — printing the token once instead:\n") {
				t.Error("unexpected messages, or a token among them")
			}
			if _, err := local.ReadAccountProvisionJournal("default"); !errors.Is(err, local.ErrAccountProvisionJournalUnavailable) {
				t.Error("the record of the signup stayed")
			}
		})
	}
}
