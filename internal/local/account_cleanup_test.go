package local

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
)

func checkSignupLockRefusal(t *testing.T, home string, before map[string]string, err error) {
	t.Helper()
	if !errors.Is(err, ErrSettingsLock) || !strings.Contains(err.Error(), "sign-up record was kept") ||
		!strings.Contains(err.Error(), "Run the same `witself account create` again to finish it") ||
		strings.Contains(err.Error(), testProvisionOperatorToken) || !maps.Equal(before, deletionSnapshot(t, home)) {
		t.Fatal("expected an unchanged home and instructions to resume the saved sign-up")
	}
}

func TestResumeDuringUnboundForget(t *testing.T) {
	home, path, acct := savedSignupForForget(t)
	signInCheck(t, os.Remove(filepath.Join(home, "config.json")))
	before := deletionSnapshot(t, home)
	shortConfigLockWait(t)
	synctest.Test(t, func(t *testing.T) {
		done := make(chan error, 1)
		var resumeErr error
		// Pause unbound deletion after planning, before removing the owner
		// file. Like forget, keep the record and skip writing settings.
		err := deleteWithWrite("test", nil, func(*Config) error {
			pending, err := PendingAccountSignup("test")
			if err != nil || pending != path {
				t.Fatal("missing interrupted sign-up")
			}
			go func() { done <- SaveProvisionedAccountDurable("test", acct, testProvisionOperatorToken) }()
			synctest.Wait()
			select {
			case <-done:
				t.Fatal("resume did not wait for the settings lock")
			default:
			}
			resumeErr = <-done
			return nil
		})
		signInCheck(t, err)
		owner, err := TokenPath("test")
		signInCheck(t, err)
		delete(before, owner)
		delete(before, filepath.Dir(owner))
		if Available("test") != nil {
			t.Fatal("resume published a binding whose owner file forget removed")
		}
		checkSignupLockRefusal(t, home, before, resumeErr)
	})
	signInCheck(t, SaveProvisionedAccountDurable("test", acct, testProvisionOperatorToken))
	if _, got, owner, err := Resolve("test"); err != nil || got != acct || owner != testProvisionOperatorToken {
		t.Fatal("retry did not recover the saved sign-up")
	}
}

func TestDeleteAfterBindingDisappears(t *testing.T) {
	for _, verb := range []string{"close", "forget"} {
		t.Run(verb, func(t *testing.T) {
			home := configTestHome(t)
			acct := Account{ID: "acc_old"}
			signInCheck(t, Save("test", acct, signInOperator))
			shortConfigLockWait(t)
			synctest.Test(t, func(t *testing.T) {
				done := make(chan error, 1)
				// A second forget still holds the lock with the old binding
				// on disk when the observed account's cleanup starts waiting.
				_, err := forgetWithWrite("test", &acct, func(cfg *Config) error {
					go func() {
						if verb == "close" {
							done <- DeleteIf("test", func(current Account) bool { return current == acct })
							return
						}
						_, err := ForgetAccount("test", &acct)
						done <- err
					}()
					synctest.Wait()
					select {
					case <-done:
						t.Fatal("cleanup did not wait for the settings lock")
					default:
					}
					return write(cfg)
				})
				signInCheck(t, err)

				// Before the waiter's next retry, recovery of a different
				// account stops just after publishing its only credential.
				signInCheck(t, Available("test"))
				owner, err := TokenPath("test")
				signInCheck(t, err)
				signInCheck(t, os.MkdirAll(filepath.Dir(owner), 0700))
				signInCheck(t, os.WriteFile(owner, []byte(testProvisionOperatorToken+"\n"), 0600))
				before := deletionSnapshot(t, home)
				if err := <-done; !errors.Is(err, ErrBindingChanged) || !maps.Equal(before, deletionSnapshot(t, home)) {
					t.Fatal("missing binding did not protect the recovering account's owner file")
				}
			})
		})
	}
}

func TestClosedAccountMissingJournalLock(t *testing.T) {
	home, path, acct := savedSignupForForget(t)
	lock := filepath.Join(filepath.Dir(path), accountProvisionJournalLockFile)
	want := deletionSnapshot(t, home)
	delete(want, path)
	signInCheck(t, os.Remove(lock))
	signInCheck(t, RemoveClosedAccountJournal("test", acct.ID))
	assertAccountProvisionPrivateTestPath(t, lock, false)
	if !maps.Equal(want, deletionSnapshot(t, home)) {
		t.Fatal("expected only the confirmed account's record to be retired and its private lock restored")
	}
}

func TestMissingJournalLockRefusal(t *testing.T) {
	for _, cause := range []string{"changed", "settings", "shared", "invalid", "collision"} {
		t.Run(cause, func(t *testing.T) {
			home, path, acct := savedSignupForForget(t)
			signInCheck(t, os.Remove(filepath.Join(filepath.Dir(path), accountProvisionJournalLockFile)))
			switch cause {
			case "changed":
				acct.ID = "acc_other"
			case "settings":
				lock := filepath.Join(home, configLockFile)
				signInCheck(t, os.Remove(lock))
				signInCheck(t, os.Mkdir(lock, 0700))
			case "shared":
				owner, err := TokenPath("test")
				signInCheck(t, err)
				signInCheck(t, os.Link(owner, filepath.Join(home, "tokens", "accounts", "other.token")))
			case "invalid":
				signInCheck(t, os.WriteFile(path, []byte("{"), 0600))
			case "collision":
				cfg, err := Load()
				signInCheck(t, err)
				cfg.Accounts["TEST"] = acct
				signInCheck(t, write(cfg))
			}
			before := deletionSnapshot(t, home)
			_, err := ForgetAccount("test", &acct)
			if err == nil || !maps.Equal(before, deletionSnapshot(t, home)) {
				t.Fatal("refusal created a lock or changed the home")
			}
		})
	}
}

func TestJournalLockCreationAdvice(t *testing.T) {
	t.Run("Windows", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("requires a Windows directory ACL rejected by sign-up")
		}
		checkJournalLockCreationAdvice(t, makeAccountProvisionTestPathReadable)
	})
	t.Run("Unix", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("requires Unix directory permissions")
		}
		checkJournalLockCreationAdvice(t, func(t *testing.T, dir string) {
			signInCheck(t, os.Chmod(dir, 0500))
			t.Cleanup(func() { signInCheck(t, os.Chmod(dir, 0700)) })
		})
	})
}

func checkJournalLockCreationAdvice(t *testing.T, restrict func(*testing.T, string)) {
	t.Helper()
	home, path, acct := savedSignupForForget(t)
	lock := filepath.Join(filepath.Dir(path), accountProvisionJournalLockFile)
	signInCheck(t, os.Remove(lock))
	restrict(t, filepath.Dir(path))
	before := deletionSnapshot(t, home)
	for _, cleanup := range []func() error{
		func() error { return RemoveClosedAccountJournal("test", acct.ID) },
		func() error { _, err := ForgetAccount("test", &acct); return err },
	} {
		err := cleanup()
		if err == nil || !strings.Contains(err.Error(), lock) || !strings.Contains(err.Error(), "witself account forget") ||
			!strings.Contains(err.Error(), "again when no witself command is running") || !maps.Equal(before, deletionSnapshot(t, home)) {
			t.Fatal("missing lock refusal changed the home or omitted the lock path or retry instructions")
		}
	}
}

func TestPendingSignupWindowsSlashes(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires a Windows drive path and its slash-separated extended spelling")
	}
	home, path, acct := savedSignupForForget(t)
	t.Setenv("WITSELF_HOME", "//?/"+filepath.ToSlash(home))
	before := deletionSnapshot(t, home)
	pending, err := PendingAccountSignup("test")
	if pending != path || !errors.Is(err, ErrAccountProvisionJournalUnsafe) || !maps.Equal(before, deletionSnapshot(t, home)) {
		t.Fatal("slash-separated extended spelling hid or changed the drive-letter record")
	}
	for _, expected := range []*Account{nil, &acct} {
		_, err := ForgetAccount("test", expected)
		if !errors.Is(err, ErrAccountProvisionJournalUnsafe) || !strings.Contains(err.Error(), path) || !maps.Equal(before, deletionSnapshot(t, home)) {
			t.Fatal("forget did not refuse the hidden sign-up unchanged")
		}
	}
}

func TestRestoredSignupSettingsRefusal(t *testing.T) {
	home, path, acct := savedSignupForForget(t)
	signInCheck(t, os.Remove(filepath.Join(filepath.Dir(path), accountProvisionJournalLockFile)))
	signInCheck(t, os.Remove(filepath.Join(home, "config.json")))
	lock := filepath.Join(home, configLockFile)
	signInCheck(t, os.Remove(lock))
	signInCheck(t, os.Mkdir(lock, 0700))
	before := deletionSnapshot(t, home)
	err := SaveProvisionedAccountDurable("test", acct, testProvisionOperatorToken)
	checkSignupLockRefusal(t, home, before, err)
	signInCheck(t, os.Remove(lock))
	signInCheck(t, SaveProvisionedAccountDurable("test", acct, testProvisionOperatorToken))
}
