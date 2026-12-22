package local

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checkDeleteLockRefusal(t *testing.T, home string, before map[string]string, err error, held bool) {
	t.Helper()
	want := "another witself command holds the settings lock; nothing was deleted. Try again."
	if !held {
		path := filepath.Join(home, configLockFile)
		// The native error for opening a directory varies by platform.
		file, _, cause := openLocalLockFileNoFollow(path, true)
		if cause == nil {
			_ = file.Close()
			t.Fatal("expected the lock fixture to refuse opening")
		}
		want = "the settings lock cannot be opened: " + path + ": " + cause.Error() +
			"; nothing was deleted. If no witself command is running, remove that file and try again."
	}
	if !errors.Is(err, ErrSettingsLock) || err.Error() != want || !maps.Equal(before, deletionSnapshot(t, home)) {
		t.Fatal("expected a settings lock refusal with the whole home unchanged")
	}
}

func TestDeleteSettingsLockOpenFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home := configTestHome(t)
	signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
	path := filepath.Join(home, configLockFile)
	signInCheck(t, os.Remove(path))
	signInCheck(t, os.Mkdir(path, 0700))
	before := deletionSnapshot(t, home)
	for _, check := range []func(string) error{CheckDelete, Delete} {
		checkDeleteLockRefusal(t, home, before, check("test"), false)
	}
}

func TestDeleteCaseCollision(t *testing.T) {
	for _, state := range []string{"bound", "unbound"} {
		t.Run(state, func(t *testing.T) {
			home := configTestHome(t)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			cfg, err := Load()
			signInCheck(t, err)
			cfg.Accounts["TeSt"] = Account{ID: "acc_other"}
			if state == "unbound" {
				delete(cfg.Accounts, "test")
			}
			signInCheck(t, write(cfg))
			before := deletionSnapshot(t, home)
			const want = `the settings bind "TeSt", which differs only in case from the requested name; nothing was deleted. When no witself command is running, forget or rename the other spelling first, then try again`
			for _, check := range []func(string) error{CheckDelete, Delete} {
				err := check("test")
				if err == nil || err.Error() != want || !maps.Equal(before, deletionSnapshot(t, home)) {
					t.Fatal("expected a case collision refusal with the whole home unchanged")
				}
			}
		})
	}
}

func TestDeleteAllFilesAfterError(t *testing.T) {
	home := configTestHome(t)
	signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
	dir := filepath.Join(home, "tokens", "accounts", "test")
	agent := filepath.Join(dir, "realms", "default", "agents", "default.token")
	owner := filepath.Join(dir, "owner.token")
	legacy := dir + ".token"
	signInCheck(t, writeAccountProvisionPrivateTestFile(legacy, []byte(signInOperator)))
	blocked := []string{agent, owner}
	err := deleteWithWrite("test", nil, func(cfg *Config) error {
		signInCheck(t, write(cfg))
		// Nonempty directories fail removal on every platform and with any privilege.
		for _, path := range blocked {
			signInCheck(t, os.Remove(path))
			signInCheck(t, os.MkdirAll(filepath.Join(path, "keep"), 0700))
		}
		return nil
	})
	if !errors.Is(err, ErrPartialDeletion) {
		t.Fatal("expected a partial deletion")
	}
	for _, path := range blocked {
		if strings.Count(err.Error(), path) != 1 {
			t.Fatal("each failed path must be reported once")
		}
	}
	if _, err := os.Lstat(legacy); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a removable file survived earlier failures")
	}
}
