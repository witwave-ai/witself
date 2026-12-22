package local

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
)

func savedSignupForForget(t *testing.T) (string, string, Account) {
	t.Helper()
	home := configTestHome(t)
	acct := Account{ID: testProvisionAccountID}
	record, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
	signInCheck(t, err)
	signInCheck(t, SaveAccountProvisionCredential("test", record.RequestFingerprint, record.ProvisionID, acct.ID, testProvisionOperatorToken))
	signInCheck(t, SaveProvisionedAccountDurable("test", acct, testProvisionOperatorToken))
	path, err := AccountProvisionJournalPath("test")
	signInCheck(t, err)
	return home, path, acct
}

// Stop at the settings commit boundary. Only the sign-up record may be
// gone, and neither another sign-up nor a settings writer can intervene.
func TestForgetBeforeSettingsWrite(t *testing.T) {
	home, path, acct := savedSignupForForget(t)
	want := deletionSnapshot(t, home)
	delete(want, path)
	stopped := errors.New("settings write interrupted")
	_, err := forgetWithWrite("test", &acct, func(*Config) error {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("sign-up record still present at the binding write")
		}
		checkJournalHeld(t, home)
		file, _, err := openLocalLockFileNoFollow(filepath.Join(home, configLockFile), false)
		signInCheck(t, err)
		defer func() { _ = file.Close() }()
		if locked, err := tryLockLocalFile(file); err != nil || locked {
			t.Fatal("settings lock not held at the binding write")
		}
		return stopped
	})
	if !errors.Is(err, stopped) || !maps.Equal(want, deletionSnapshot(t, home)) {
		t.Fatal("interrupted forget must leave the binding and all credentials intact")
	}
	pending, err := ForgetAccount("test", &acct)
	signInCheck(t, err)
	if pending != "" || Available("test") != nil {
		t.Fatal("a second forget did not finish local cleanup")
	}
}

func TestForgetMissingJournalLock(t *testing.T) {
	home, path, acct := savedSignupForForget(t)
	signInCheck(t, os.Remove(filepath.Join(filepath.Dir(path), accountProvisionJournalLockFile)))
	if _, err := ForgetAccount("test", &acct); err != nil || Available("test") != nil || AgentTokensLeft("test") {
		t.Fatal("forget did not finish cleanup of a restored sign-up")
	}
	assertAccountProvisionPrivateTestPath(t, filepath.Join(home, "journal", "account-provision", accountProvisionJournalLockFile), false)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("forget left the completed sign-up behind")
	}
}

func TestForgetLateSignup(t *testing.T) {
	home, path, acct := savedSignupForForget(t)
	signInCheck(t, os.Remove(path))
	lock, _, err := openLocalLockFileNoFollow(filepath.Join(home, configLockFile), false)
	signInCheck(t, err)
	defer func() { _ = lock.Close() }()
	signInCheck(t, lockLocalFile(lock))
	synctest.Test(t, func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			_, err := ForgetAccount("test", &acct)
			done <- err
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("forget did not wait for the settings lock")
		default:
		}
		// The first lookup saw no record. Publish one before the retry.
		_, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
		signInCheck(t, err)
		signInCheck(t, unlockLocalFile(lock))
		before := deletionSnapshot(t, home)
		if err := <-done; err == nil || !maps.Equal(before, deletionSnapshot(t, home)) {
			t.Fatal("forget passed an unlocked record or changed the home")
		}
	})
}
