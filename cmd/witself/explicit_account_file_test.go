package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
)

func TestExplicitAccountFileRefused(t *testing.T) {
	const owner = "work"
	const id = "acc_work"
	const realm = "realm_abcdefghijklmnop"
	for _, tc := range []struct {
		name   string
		args   []string
		advice string
	}{
		{"alias-request", []string{"realm", "email-alias", "request", "--realm", realm, "--alias", "sample", "--account-id", id}, "replace --account-id and --token-file with --account work"},
		{"alias-list", []string{"realm", "email-alias", "list", "--realm", realm, "--account-id", id}, "replace --account-id and --token-file with --account work"},
		{"domain-request", []string{"email-domain", "request", "--domain", "example.com", "--account-id", id}, "replace --account-id and --token-file with --account work"},
		{"domain-list", []string{"email-domain", "list", "--account-id", id}, "replace --account-id and --token-file with --account work"},
		{"close", []string{"account", "close", "--account", id, "--yes"}, "replace --account acc_ID and --token-file with --account work"},
		{"adopt", []string{"account", "adopt", "--id", id, "--name", "second"}, "already saved as work"},
		{"login", []string{"auth", "login"}, "witself auth login --endpoint URL --bootstrap-token-file FILE"},
	} {
		for _, source := range []string{"routed", "hosted", "directory", "link"} {
			t.Run(tc.name+"/"+source, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("WITSELF_HOME", filepath.Join(home, ".witself"))
				var requests, received atomic.Int32
				credential := rand.Text()
				other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					body, _ := io.ReadAll(r.Body)
					if strings.Contains(r.Header.Get("Authorization"), credential) || bytes.Contains(body, []byte(credential)) {
						received.Add(1)
					}
					// Adoption looks up the cell before authenticating there.
					if strings.HasPrefix(r.URL.Path, "/v1/directory/") {
						_ = json.NewEncoder(w).Encode(map[string]any{"cell": map[string]string{"cell": "hosted", "endpoint": "http://" + r.Host}})
						return
					}
					w.WriteHeader(http.StatusUnauthorized)
				}))
				defer other.Close()
				var route *local.Route
				if source == "routed" {
					issuer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
						t.Error("unexpected request to issuer")
					}))
					defer issuer.Close()
					route = &local.Route{Kind: "local", Endpoint: issuer.URL}
				}
				if err := local.Save(owner, local.Account{ID: id, Route: route}, credential); err != nil {
					t.Fatal(err)
				}
				path, err := local.TokenPath(owner)
				if err != nil {
					t.Fatal(err)
				}
				if source == "link" {
					link := filepath.Join(home, "link")
					if err := os.Symlink(path, link); err != nil {
						t.Skipf("cannot create symlink: %v", err)
					}
					path = link
				}
				if source == "directory" {
					// Opening this as a file would report a read error instead of the owner.
					path = filepath.Dir(path)
				}
				flag := "--token-file"
				if tc.name == "login" {
					flag = "--bootstrap-token-file"
				}
				args := append(tc.args, "--endpoint", other.URL, flag, path)
				unchanged := assertHomeUnchanged(t, home)
				stdout, stderr, code := capturePlanCLI(t, func() int { return run(args) })
				unchanged()
				if requests.Load() != 0 {
					t.Fatalf("wrong server received %d requests, %d with the saved credential", requests.Load(), received.Load())
				}
				if code != 1 || stdout != "" || strings.Contains(stderr, credential) || !strings.Contains(stderr, tc.advice) ||
					(tc.name != "login" && !strings.Contains(stderr, "witself account status --account work")) {
					t.Fatalf("expected owner refusal and a recovery command, exit %d", code)
				}
			})
		}
	}
}
