package main

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTokenCreateIndependentOutputPaths(t *testing.T) {
	for _, kind := range []string{"operator", "agent", "curator"} {
		for _, tc := range []struct{ name, path string }{
			{"sibling", "../result"},
			{"new-child", "new/sub/result"},
			{"new-sibling-dir", "../exports/new/result"},
			{"new-link-target", "current"},
			{"leading-space", " result"},
			{"trailing-space", "result "},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				for _, key := range []string{"HOME", "WITSELF_HOME", "DSH_HOME"} {
					t.Setenv(key, t.TempDir())
				}
				t.Setenv("WITSELF_ACCOUNT", "")
				work := filepath.Join(t.TempDir(), "work")
				if err := os.Mkdir(work, 0700); err != nil {
					t.Fatal(err)
				}
				t.Chdir(work)
				want := tc.path
				if tc.name == "new-link-target" {
					want = "result"
					if err := os.Symlink(want, tc.path); err != nil {
						t.Fatal(err)
					}
				}
				input, fresh := rand.Text(), rand.Text()
				if err := os.WriteFile("input", []byte(input), 0600); err != nil {
					t.Fatal(err)
				}
				issuer := tokenIssuer(t, input, fresh)
				args := []string{"token", "create", "--endpoint", issuer.url, "--token-file", "input", "--out", tc.path}
				if kind == "operator" {
					args = append(args, "--operator")
				} else {
					args = append(args, "--agent", "agt_fresh")
				}
				if kind == "curator" {
					args = append(args, "--profile", "curator-preview", "--name", "review", "--ttl", "1h")
				}
				stdout, stderr, code := capturePlanCLI(t, func() int { return run(args) })
				if code != 0 || stdout != "" || issuer.requests.Load() != 1 || strings.Contains(stderr, fresh) {
					t.Fatalf("independent output failed, exit %d, requests %d", code, issuer.requests.Load())
				}
				info, err := os.Stat(want)
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatal("expected a private file at the literal destination")
				}
				if data, err := os.ReadFile(want); err != nil || string(data) != fresh+"\n" {
					t.Error("expected just the minted credential at the literal destination")
				}
			})
		}
	}
}

func TestTokenCreateMissingTargetOwner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Dir(connectionRouteTestHome(t, nil))
	t.Chdir(t.TempDir())
	if err := os.Mkdir("links", 0700); err != nil {
		t.Fatal(err)
	}
	// Resolving "current" relative to the working directory, or cleaning
	// ".." before following "alias", would lose the saved owner.
	for link, target := range map[string]string{
		"links/current": "alias/../missing/sub/result ",
		"links/alias":   dir,
		"loop":          "loop",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	input := rand.Text()
	if err := os.WriteFile("input", []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	issuer := tokenIssuer(t, input, rand.Text())
	defer assertHomeUnchanged(t, os.Getenv("WITSELF_HOME"))()
	for _, out := range []string{"links/current", "links/alias/../missing/sub/result ", "loop"} {
		stdout, stderr, code := capturePlanCLI(t, func() int {
			return tokenCreate([]string{"--operator", "--endpoint", issuer.url, "--token-file", "input", "--out", out})
		})
		if code != 1 || stdout != "" || issuer.requests.Load() != 0 {
			t.Errorf("%s should fail before issuance", out)
		}
		if out != "loop" && !strings.Contains(stderr, "--out belongs to --account "+connectionRouteAccount) {
			t.Errorf("%s lost its owner", out)
		}
	}
	if _, err := os.Stat("links/current"); !errors.Is(err, os.ErrNotExist) {
		t.Error("expected the target to remain absent")
	}
}
