//go:build !windows

package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func useProvisionParentSync(t *testing.T, sync func(string) error) {
	t.Helper()
	previous := syncAccountProvisionParentDirectory
	t.Cleanup(func() { syncAccountProvisionParentDirectory = previous })
	syncAccountProvisionParentDirectory = sync
}

// A parent sync covers only the children already present when it runs.
func recordProvisionParentSyncs(t *testing.T, publication string, children []string) func() {
	t.Helper()
	seen := make(map[string]bool, len(children))
	useProvisionParentSync(t, func(parent string) error {
		if _, err := os.Lstat(publication); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("parent sync after publication or publication unreadable: %v", err)
		}
		expected := false
		for _, child := range children {
			if filepath.Dir(child) != filepath.Clean(parent) {
				continue
			}
			expected = true
			if info, err := os.Lstat(child); err == nil && privateAccountProvisionJournalDirectory(info) {
				seen[child] = true
			}
		}
		if !expected {
			t.Errorf("unexpected parent sync: %s", parent)
		}
		return syncAccountProvisionJournalDirectory(parent)
	})
	return func() {
		for _, child := range children {
			if !seen[child] {
				t.Errorf("no parent sync after directory existed and before publication: %s", child)
			}
		}
	}
}

func TestLocalSignInDirectoryParentsSync(t *testing.T) {
	for _, state := range []string{"existing-home-and-accounts", "missing-home-and-parent", "existing-chains"} {
		t.Run(state, func(t *testing.T) {
			parent := filepath.Join(t.TempDir(), "parent")
			home := filepath.Join(parent, "home")
			t.Setenv("WITSELF_HOME", home)
			journal := filepath.Join(home, "journal")
			journals := filepath.Join(journal, "account-provision")
			tokens := filepath.Join(home, "tokens")
			accounts := filepath.Join(tokens, "accounts")
			account := filepath.Join(accounts, "test")
			realms := filepath.Join(account, "realms")
			realm := filepath.Join(realms, "default")
			agents := filepath.Join(realm, "agents")
			children := []string{journal, journals, tokens, accounts, account, realms, realm, agents}
			switch state {
			case "existing-home-and-accounts":
				signInCheck(t, os.MkdirAll(accounts, 0o700))
			case "missing-home-and-parent":
				children = append([]string{parent, home}, children...)
			case "existing-chains":
				signInCheck(t, os.MkdirAll(journals, 0o700))
				signInCheck(t, os.MkdirAll(agents, 0o700))
			}
			checkSyncs := recordProvisionParentSyncs(t, filepath.Join(home, "config.json"), children)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			checkSyncs()
		})
	}
}

func TestLocalSignInDirectoryParentSyncFailure(t *testing.T) {
	home := configTestHome(t)
	signInCheck(t, SaveLocalSignIn("existing", signInTestAccount(), signInOperator, signInAgent))
	config := filepath.Join(home, "config.json")
	before, err := os.Lstat(config)
	signInCheck(t, err)
	account := filepath.Join(home, "tokens", "accounts", "test")
	realms := filepath.Join(account, "realms")
	signInCheck(t, os.MkdirAll(realms, 0o700))
	keep, err := os.Lstat(realms)
	signInCheck(t, err)
	useProvisionParentSync(t, func(parent string) error {
		if parent == realms {
			return errors.New("ancestor sync failed")
		}
		return syncAccountProvisionJournalDirectory(parent)
	})
	if err := SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent); !errors.Is(err, ErrAccountProvisionJournalStorage) {
		t.Fatalf("ancestor sync failure got %v, want journal storage error", err)
	}
	if after, err := os.Lstat(config); err != nil || !os.SameFile(before, after) {
		t.Fatal("ancestor sync failure replaced existing config")
	}
	if after, err := os.Lstat(realms); err != nil || !os.SameFile(keep, after) {
		t.Fatal("ancestor sync failure removed a pre-existing directory")
	}
	for _, path := range []string{filepath.Join(account, "owner.token"), filepath.Join(realms, "default")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ancestor sync failure left an uncommitted path: %s", path)
		}
	}
}

func TestHostedProvisionDirectoryParentsSync(t *testing.T) {
	t.Run("journal", func(t *testing.T) {
		home := configTestHome(t)
		journal := filepath.Join(home, "journal")
		journals := filepath.Join(journal, "account-provision")
		signInCheck(t, os.Mkdir(journal, 0o700))
		checkSyncs := recordProvisionParentSyncs(t, filepath.Join(journals, "test.json"), []string{journal, journals})
		_, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
		signInCheck(t, err)
		checkSyncs()
	})
	t.Run("credential", func(t *testing.T) {
		home := configTestHome(t)
		record, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
		signInCheck(t, err)
		signInCheck(t, SaveAccountProvisionCredential("test", testAccountProvisionFingerprint, record.ProvisionID,
			testProvisionAccountID, testProvisionOperatorToken))
		tokens := filepath.Join(home, "tokens")
		accounts := filepath.Join(tokens, "accounts")
		account := filepath.Join(accounts, "test")
		signInCheck(t, os.MkdirAll(accounts, 0o700))
		checkSyncs := recordProvisionParentSyncs(t, filepath.Join(home, "config.json"), []string{tokens, accounts, account})
		signInCheck(t, SaveProvisionedAccountDurable("test", Account{ID: testProvisionAccountID}, testProvisionOperatorToken))
		checkSyncs()
	})
}

func TestHostedProvisionDirectoryParentSyncFailure(t *testing.T) {
	home := configTestHome(t)
	journal := filepath.Join(home, "journal")
	signInCheck(t, os.Mkdir(journal, 0o700))
	before, err := os.Lstat(journal)
	signInCheck(t, err)
	useProvisionParentSync(t, func(parent string) error {
		if parent == journal {
			return errors.New("journal parent sync failed")
		}
		return syncAccountProvisionJournalDirectory(parent)
	})
	if _, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint); !errors.Is(err, ErrAccountProvisionJournalStorage) {
		t.Fatalf("journal parent sync failure got %v, want journal storage error", err)
	}
	if _, err := os.Lstat(filepath.Join(journal, "account-provision", "test.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("journal parent sync failure left a journal record")
	}
	if after, err := os.Lstat(journal); err != nil || !os.SameFile(before, after) {
		t.Fatal("journal parent sync failure removed a pre-existing directory")
	}
}
