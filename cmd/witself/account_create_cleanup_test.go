package main

import (
	"encoding/json"
	"errors"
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
