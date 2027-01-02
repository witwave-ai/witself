//go:build windows

package local

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// closedTestFolder makes a folder whose new files and folders inherit the rights
// of the user, SYSTEM and Administrators, as in the profile of a user. The list
// of t.TempDir can name others, such as the session of the login.
func closedTestFolder(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "profile")
	signInCheck(t, os.Mkdir(path, 0o700))
	makeClosedTestFolder(t, path)
	return path
}

func makeClosedTestFolder(t *testing.T, path string) {
	t.Helper()
	setInheritableTestRights(t, path, "")
}

// setInheritableTestRights gives an empty folder the list, with further entries.
func setInheritableTestRights(t *testing.T, path, more string) {
	t.Helper()
	user, err := accountProvisionWindowsUser()
	if err != nil {
		t.Fatal(err)
	}
	principals, err := accountProvisionWindowsPrincipals(user)
	if err != nil {
		t.Fatal(err)
	}
	descriptor := accountProvisionWindowsTestDescriptor(t, "O:"+user.String()+"D:P"+
		strings.ReplaceAll(accountProvisionWindowsTestGrants(principals), "(A;;", "(A;OICI;")+more)
	defer runtime.KeepAlive(descriptor)
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		t.Fatal("the list of the fixture is missing")
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		user, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

// openTestFolder hands on a right to read for everybody as well.
func openTestFolder(t *testing.T) string {
	t.Helper()
	path := closedTestFolder(t)
	setInheritableTestRights(t, path, "(A;OICI;FR;;;WD)")
	return path
}

// writeInheritedTestFile makes the file as a copy or an earlier release does and
// returns its rights.
func writeInheritedTestFile(t *testing.T, path string, raw []byte) string {
	t.Helper()
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if privateStoreFile(path, info) {
		t.Fatal("the fixture file is private already")
	}
	return accountProvisionTestPathRights(t, path)
}

func makeTestJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("make a junction: %v: %s", err, out)
	}
}

func TestExplicitRecoveryWindows(t *testing.T) {
	artifact, _ := newLocalRecoveryArtifact(t, 1)
	read := func(t *testing.T, path string, want error) {
		t.Helper()
		got, _, err := ReadRecoveryArtifact(path)
		if !errors.Is(err, want) || (want == nil) != bytes.Equal(got, artifact) {
			t.Fatalf("read %d of %d bytes, %v, want %v", len(got), len(artifact), err, want)
		}
	}
	t.Run("copied_file", func(t *testing.T) {
		path := filepath.Join(closedTestFolder(t), "key.recovery")
		rights := writeInheritedTestFile(t, path, artifact)
		read(t, path, nil)
		if accountProvisionTestPathRights(t, path) != rights {
			t.Fatal("reading the file changed its rights")
		}
	})
	t.Run("readable_file", func(t *testing.T) {
		path := filepath.Join(closedTestFolder(t), "key.recovery")
		writeInheritedTestFile(t, path, artifact)
		makeAccountProvisionTestPathReadable(t, path)
		read(t, path, ErrAgentVaultKeyRecoveryUnsafe)
	})
	t.Run("copied_to_open_folder", func(t *testing.T) {
		path := filepath.Join(openTestFolder(t), "key.recovery")
		writeInheritedTestFile(t, path, artifact)
		read(t, path, ErrAgentVaultKeyRecoveryUnsafe)
	})
	t.Run("managed_file", func(t *testing.T) {
		configTestHome(t)
		stored, metadata := newLocalRecoveryArtifact(t, 1)
		path, err := CreateAgentVaultKeyRecovery("default", "default", "scott", stored)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(copyInheritedTestFile(t, stored), path); err != nil {
			t.Fatal(err)
		}
		if got, _, err := ReadAgentVaultKeyRecovery("default", "default", "scott", metadata.AVK.ID, metadata.AVK.Version); got != nil || !errors.Is(err, ErrAgentVaultKeyRecoveryUnsafe) {
			t.Fatalf("read a file of the managed store with inherited rights = %d bytes, %v, want unsafe", len(got), err)
		}
	})
	t.Run("capital_letters", func(t *testing.T) {
		path := filepath.Join(closedTestFolder(t), "key.recovery")
		if err := WriteRecoveryArtifact(strings.ToUpper(path), artifact); err != nil {
			t.Fatalf("export to the path in capital letters = %v", err)
		}
		read(t, strings.ToUpper(path), nil)
		read(t, path, nil)
	})
	t.Run("junction", func(t *testing.T) {
		folder, link := closedTestFolder(t), filepath.Join(t.TempDir(), "link")
		below := filepath.Join(folder, "below")
		if err := os.Mkdir(below, 0o700); err != nil {
			t.Fatal(err)
		}
		makeTestJunction(t, link, folder)
		for _, parts := range [][]string{{}, {"below"}} {
			direct, linked := filepath.Join(append([]string{folder}, parts...)...), filepath.Join(append([]string{link}, parts...)...)
			if err := WriteRecoveryArtifact(filepath.Join(linked, "export"), artifact); !errors.Is(err, ErrAgentVaultKeyRecoveryUnsafe) {
				t.Fatalf("export through a junction = %v, want unsafe", err)
			}
			if _, err := os.Lstat(filepath.Join(direct, "export")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the refused export left a file: %v", err)
			}
			writeInheritedTestFile(t, filepath.Join(direct, "key.recovery"), artifact)
			read(t, filepath.Join(linked, "key.recovery"), ErrAgentVaultKeyRecoveryUnsafe)
			read(t, filepath.Join(direct, "key.recovery"), nil)
		}
	})
	t.Run("missing_folder", func(t *testing.T) {
		path := filepath.Join(closedTestFolder(t), "missing", "key.recovery")
		read(t, path, ErrAgentVaultKeyRecoveryUnavailable)
		if err := WriteRecoveryArtifact(path, artifact); !errors.Is(err, ErrAgentVaultKeyRecoveryUnavailable) {
			t.Fatalf("export to a missing folder = %v, want unavailable", err)
		}
	})
	t.Run("folder_keeps_rights", func(t *testing.T) {
		folder := openTestFolder(t)
		rights, path := accountProvisionTestPathRights(t, folder), filepath.Join(folder, "key.recovery")
		if err := WriteRecoveryArtifact(path, artifact); err != nil {
			t.Fatal(err)
		}
		if accountProvisionTestPathRights(t, folder) != rights {
			t.Fatal("the export changed the rights of the folder")
		}
		assertAccountProvisionPrivateTestPath(t, path, false)
		read(t, path, nil)
	})
	t.Run("folders_stay", func(t *testing.T) {
		folder := closedTestFolder(t)
		below := filepath.Join(folder, "below")
		if err := os.Mkdir(below, 0o700); err != nil {
			t.Fatal(err)
		}
		called := false
		if err := withRecoveryFolders(filepath.Join(below, "key.recovery"), func(_, _ string, _ os.FileInfo) error {
			called = true
			for _, path := range []string{below, folder} {
				if os.Rename(path, path+"-moved") == nil {
					t.Errorf("%s was renamed during the use", path)
				}
			}
			return nil
		}); err != nil || !called {
			t.Fatalf("use = %t, %v", called, err)
		}
		for _, path := range []string{below, folder} {
			if err := os.Rename(path, path+"-moved"); err != nil {
				t.Fatalf("a folder stayed open after the use: %v", err)
			}
		}
	})
}

// copyInheritedTestFile returns a file with inherited rights. A rename within the
// volume keeps them.
func copyInheritedTestFile(t *testing.T, raw []byte) string {
	t.Helper()
	path := filepath.Join(closedTestFolder(t), "copy")
	writeInheritedTestFile(t, path, raw)
	return path
}

func TestSettingsFileWindows(t *testing.T) {
	t.Run("next_signup", func(t *testing.T) {
		home := configTestHome(t)
		signInCheck(t, Save("first", Account{ID: "acc_first"}, signInOperator))
		signInCheck(t, SetEmail("first", "new@example.invalid"))
		assertAccountProvisionPrivateTestPath(t, filepath.Join(home, "config.json"), false)
		if err := AvailableAccountProvisionName("second"); err != nil {
			t.Fatalf("the signup for another name = %v", err)
		}
	})
	t.Run("token_folders", func(t *testing.T) {
		home := configTestHome(t)
		signInCheck(t, Save("first", Account{ID: "acc_first"}, signInOperator))
		path := home
		for _, part := range []string{"tokens", "accounts", "first"} {
			path = filepath.Join(path, part)
			assertAccountProvisionPrivateTestPath(t, path, true)
		}
		assertAccountProvisionPrivateTestPath(t, filepath.Join(path, "owner.token"), false)
	})
	t.Run("drive_without_access_lists", func(t *testing.T) {
		configTestHome(t)
		signInCheck(t, Save("first", Account{ID: "acc_first"}, oldTestToken))
		path, err := TokenPath("first")
		signInCheck(t, err)
		before, original, refused := openedFileInfo(t, path), createPrivateTokenTemp, 0
		t.Cleanup(func() { createPrivateTokenTemp = original })
		createPrivateTokenTemp = func(directory, pattern string) (*os.File, error) {
			return createAccountProvisionPrivateTempWith(directory, pattern, func(path string) (*os.File, error) {
				// Such a drive ignores the private list, so the check of the new file fails.
				file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
				signInCheck(t, err)
				info, err := file.Stat()
				signInCheck(t, err)
				err = validateAccountProvisionPrivateFileHandle(file, path, info)
				if errors.Is(err, ErrAccountProvisionJournalUnsafe) {
					refused++
				}
				signInCheck(t, file.Close())
				return nil, err
			})
		}
		signInCheck(t, RefreshHostedToken("first", "acc_first", newTestToken))
		checkTokenFile(t, path, newTestToken)
		if refused != 1 || !sameTestFile(t, before, path) {
			t.Errorf("%d new files were refused, want one, and the token written in place", refused)
		}
		if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
			t.Errorf("the refresh left %d files in the folder of the token, %v, want one", len(entries), err)
		}
	})
	t.Run("existing_token_folders", func(t *testing.T) {
		home := filepath.Join(closedTestFolder(t), ".witself")
		t.Setenv("WITSELF_HOME", home)
		tokens := filepath.Join(home, "tokens")
		signInCheck(t, os.MkdirAll(tokens, 0o700))
		rights := accountProvisionTestPathRights(t, tokens)
		signInCheck(t, Save("first", Account{ID: "acc_first"}, signInOperator))
		if accountProvisionTestPathRights(t, tokens) != rights {
			t.Fatal("the command changed the rights of a folder that was there")
		}
		assertAccountProvisionPrivateTestPath(t, filepath.Join(tokens, "accounts"), true)
	})
	t.Run("home_behind_junction", func(t *testing.T) {
		target, link := closedTestFolder(t), filepath.Join(t.TempDir(), "link")
		makeTestJunction(t, link, target)
		if keepsPrivateFiles(link) || !keepsPrivateFiles(target) {
			t.Fatal("only the real folder can be trusted with a private file")
		}
		t.Setenv("WITSELF_HOME", link)
		signInCheck(t, Save("first", Account{ID: "acc_first"}, signInOperator))
		signInCheck(t, SetEmail("first", "new@example.invalid"))
		if info, err := os.Lstat(filepath.Join(target, "config.json")); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("the settings are not in the folder behind the junction: %v", err)
		}
		if _, account, token, err := Resolve("first"); err != nil || account.Email != "new@example.invalid" || token != signInOperator {
			t.Fatalf("the account behind the junction is not usable: %v", err)
		}
	})
	t.Run("home_on_network", func(t *testing.T) {
		folder := closedTestFolder(t)
		home := `\\localhost\` + strings.Replace(folder, ":", "$", 1)
		if info, err := os.Stat(home); err != nil || !info.IsDir() {
			t.Skipf("the drive is not shared with its administrators: %v", err)
		}
		if keepsPrivateFiles(home) {
			t.Fatal("a folder on another machine was trusted with a private file")
		}
		t.Setenv("WITSELF_HOME", home)
		signInCheck(t, Save("first", Account{ID: "acc_first"}, signInOperator))
		signInCheck(t, SetEmail("first", "new@example.invalid"))
		if _, account, token, err := Resolve("first"); err != nil || account.Email != "new@example.invalid" || token != signInOperator {
			t.Fatalf("the account on the network is not usable: %v", err)
		}
	})
	t.Run("read_during_replacement", func(t *testing.T) {
		home := configTestHome(t)
		signInCheck(t, Save("first", Account{ID: "acc_first"}, signInOperator))
		// A rename holds the right to delete the file, and only readers that
		// share it can open the file then.
		renaming, err := openPrivateStoreObject(filepath.Join(home, "config.json"), windows.DELETE)
		signInCheck(t, err)
		defer closeAccountProvisionWindowsTestFile(t, renaming)
		if cfg, err := Load(); err != nil || cfg.Accounts["first"].ID != "acc_first" {
			t.Fatalf("read the settings while another command replaces them = %v", err)
		}
	})
	t.Run("linked_settings", func(t *testing.T) {
		home := configTestHome(t)
		elsewhere := filepath.Join(closedTestFolder(t), "settings.json")
		writeInheritedTestFile(t, elsewhere, []byte(`{"accounts":{"first":{"id":"acc_first"}}}`))
		if err := os.Symlink(elsewhere, filepath.Join(home, "config.json")); err != nil {
			t.Fatalf("native link fixture unavailable: %v", err)
		}
		if cfg, err := Load(); err != nil || cfg.Accounts["first"].ID != "acc_first" {
			t.Fatalf("settings behind a link were not read: %v", err)
		}
	})
}
