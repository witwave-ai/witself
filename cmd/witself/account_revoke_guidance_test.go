package main

import (
	"crypto/rand"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAccountForgetRevokeGuidance(t *testing.T) {
	const account = "field-lab"
	f := liSetup(t)
	liSave(t, account)
	t.Setenv("WITSELF_ACCOUNT", "ambient")
	named := managedOperatorTokenPath(account, "spare")
	liMust(t, os.MkdirAll(filepath.Dir(named), 0o700))
	liMust(t, os.WriteFile(named, []byte("fixture"), 0o600))
	before := lcaTree(t, f.parent)

	stdout, stderr, code := capturePlanCLI(t, func() int {
		return run([]string{"account", "forget", "--account", account})
	})
	if code != 2 || stdout != "" {
		t.Fatalf("unconfirmed forget returned %d, want exit 2 and empty stdout", code)
	}
	if !maps.Equal(before, lcaTree(t, f.parent)) {
		t.Fatal("unconfirmed forget changed the local fixture")
	}
	want := "revoke them first with `witself token revoke --account " + account + " --operator --name NAME --yes`."
	if strings.Count(stderr, "witself token revoke") != 1 || !strings.Contains(stderr, want) {
		t.Fatal("expected one pre-confirmation revoke hint with the explicit account and NAME placeholder")
	}
}

func TestNamedOperatorRevokeGuidance(t *testing.T) {
	const account, name = "build-team", "release-laptop"
	issuer := tokenIssuer(t, connectionRouteOwner, rand.Text())
	connectionRouteTestNamedHome(t, account, issuer.route())
	blackholeRouteDirectory(t)
	t.Setenv("WITSELF_ACCOUNT", "ambient")

	stdout, stderr, code := capturePlanCLI(t, func() int {
		return run([]string{"token", "create", "--account", account, "--operator", "--name", name})
	})
	if code != 0 || stdout != "" {
		t.Fatalf("managed operator creation returned %d, want exit 0 and empty stdout", code)
	}
	if _, err := os.Stat(managedOperatorTokenPath(account, name)); err != nil || issuer.requests.Load() != 1 {
		t.Fatal("expected one request and a saved named operator token")
	}
	want := "revoke it later by name: witself token revoke --account " + account + " --operator --name " + name + " --yes\n"
	if strings.Count(stderr, "witself token revoke") != 1 || !strings.Contains(stderr, want) {
		t.Fatal("expected one managed revoke hint with the selected account and operator name")
	}
}
