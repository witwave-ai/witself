package main

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
)

func TestLegacyOperatorFileOwner(t *testing.T) {
	f, p := routeInstallFixture(t)
	saveInstallFixture(t, f.cfg)
	path, err := local.TokenPath(f.cfg.Account)
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(f.witselfHome, "tokens", "accounts", f.cfg.Account+".token")
	if err := os.Rename(path, legacy); err != nil {
		t.Fatal(err)
	}
	check := func(file string) string {
		t.Helper()
		defer assertHomeUnchanged(t, f.root)()
		_, stderr, code := capturePlanCLI(t, func() int {
			return run([]string{"realm", "list", "--token-file", file, "--endpoint", p.hosted.url})
		})
		p.require(t, 0, 0, 0)
		if code != 1 || strings.Contains(stderr, filepath.Base(file)) {
			t.Errorf("legacy operator refusal must not use a filename as an account, exit %d", code)
		}
		return stderr
	}
	if !strings.Contains(check(legacy), "--account "+f.cfg.Account+" at "+p.routed.url) {
		t.Error("legacy operator refusal must name the account and its route")
	}
	invalid := filepath.Join(filepath.Dir(legacy), "invalid_name.token")
	if err := os.Rename(legacy, invalid); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(check(invalid), "invalid_name") {
		t.Error("invalid legacy stem became an account selector")
	}
}

func TestRelativeOperatorOutput(t *testing.T) {
	f, p := routeInstallFixture(t)
	saveInstallFixture(t, f.cfg)
	var requests atomic.Int32
	input, fresh := rand.Text(), rand.Text()
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/operators/self/tokens" || r.Header.Get("Authorization") != "Bearer "+input {
			t.Error("unexpected token creation request")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"operator_token": fresh})
	}))
	t.Cleanup(issuer.Close)
	dir := filepath.Join(f.root, "work")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := os.WriteFile("operator", []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	create := func(out string) (string, string, int) {
		return capturePlanCLI(t, func() int {
			return run([]string{"token", "create", "--operator", "--account", f.cfg.Account, "--endpoint", issuer.URL, "--token-file", "operator", "--out", out})
		})
	}
	managed := filepath.Join(f.witselfHome, "tokens", "accounts", f.cfg.Account)
	if err := os.Symlink(filepath.Join(managed, "realms"), "alias"); err != nil {
		t.Fatal(err)
	}
	// Lexically cleaning this path first would put the file in the work folder.
	out := filepath.FromSlash("alias/../extra")
	unchanged := assertHomeUnchanged(t, f.root)
	_, stderr, code := create(out)
	unchanged()
	p.require(t, 0, 0, 0)
	if code != 1 || requests.Load() != 0 || !strings.Contains(stderr, "Rerun witself token create with --out FILE outside saved accounts") {
		t.Errorf("expected independent destination advice, exit %d", code)
	}

	// Even though the destination is missing, the link itself exists.
	if err := os.Symlink(filepath.Join(managed, "extra"), filepath.Join(f.root, "dangling")); err != nil {
		t.Fatal(err)
	}
	unchanged = assertHomeUnchanged(t, f.root)
	_, _, code = create(filepath.Join("..", "dangling"))
	unchanged()
	p.require(t, 0, 0, 0)
	if code != 1 || requests.Load() != 0 {
		t.Errorf("dangling link must be refused before creation, exit %d", code)
	}

	defer assertHomeUnchanged(t, f.witselfHome)()
	for _, out := range []string{"new", filepath.Join("..", "sibling")} {
		before := requests.Load()
		stdout, _, code := create(out)
		p.require(t, 0, 0, 0)
		data, err := os.ReadFile(out)
		if code != 0 || stdout != "" || requests.Load() != before+1 || err != nil || string(data) != fresh+"\n" {
			t.Errorf("new relative output %q: exit %d, requests %d", out, code, requests.Load()-before)
		}
	}
}
