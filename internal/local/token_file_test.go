package local

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"syscall"
	"testing"
)

const (
	oldTestToken = "synthetic-old-token-that-is-longer-than-the-new-one"
	newTestToken = "synthetic-new-token"
)

func checkTokenFile(t *testing.T, path, want string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != want+"\n" {
		t.Errorf("%s does not hold exactly the expected token", filepath.Base(path))
	}
}

// openedFileInfo reads the identity now. On Windows os.Stat reads it only at
// the comparison, when a new file already has the name.
func openedFileInfo(t *testing.T, path string) os.FileInfo {
	t.Helper()
	file, err := os.Open(path)
	signInCheck(t, err)
	info, err := file.Stat()
	signInCheck(t, err)
	signInCheck(t, file.Close())
	return info
}

func sameTestFile(t *testing.T, before os.FileInfo, path string) bool {
	t.Helper()
	return os.SameFile(before, openedFileInfo(t, path))
}

func TestRefreshHostedTokenPublishesNewFile(t *testing.T) {
	configTestHome(t)
	signInCheck(t, Save("test", Account{ID: "acc_old"}, oldTestToken))
	path, err := TokenPath("test")
	signInCheck(t, err)
	before := openedFileInfo(t, path)
	signInCheck(t, RefreshHostedToken("test", "acc_old", newTestToken))
	checkTokenFile(t, path, newTestToken)
	if sameTestFile(t, before, path) {
		t.Error("the refresh wrote into the old token file")
	}
	info, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Error("the refreshed token is not private")
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Error("the refresh left another file beside the token")
	}
}

func TestTokenFileWrittenInPlace(t *testing.T) {
	refusal := errors.New("refused")
	for _, step := range []string{"create", "rename"} {
		create, rename := os.CreateTemp, os.Rename
		if step == "create" {
			create = func(string, string) (*os.File, error) { return nil, refusal }
		} else {
			rename = func(string, string) error { return refusal }
		}
		t.Run(step+"/existing", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "token")
			signInCheck(t, os.WriteFile(path, []byte(oldTestToken+"\n"), 0o600))
			before := openedFileInfo(t, path)
			if err := writeTokenFile(path, newTestToken, create, rename); err != nil {
				t.Fatalf("a closed folder refused the token: %v", err)
			}
			checkTokenFile(t, path, newTestToken)
			if !sameTestFile(t, before, path) {
				t.Error("expected the same file")
			}
		})
		t.Run(step+"/absent", func(t *testing.T) {
			dir := t.TempDir()
			if err := writeTokenFile(filepath.Join(dir, "token"), newTestToken, create, rename); !errors.Is(err, refusal) {
				t.Errorf("got %v, want the refusal", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Error("the refused write left a file")
			}
		})
	}
}

// Only Windows gives the two functions different results. Elsewhere this row
// can ask which one made the temporary file, and nothing about access lists.
func TestTokenFileTemporaryFunction(t *testing.T) {
	for _, command := range []string{"WriteTokenFile", "RefreshHostedToken"} {
		for _, state := range []string{"existing", "refused", "absent"} {
			t.Run(command+"/"+state, func(t *testing.T) {
				configTestHome(t)
				signInCheck(t, Save("test", Account{ID: "acc_old"}, oldTestToken))
				path, err := TokenPath("test")
				signInCheck(t, err)
				refresh := func() error { return RefreshHostedToken("test", "acc_old", newTestToken) }
				if command == "WriteTokenFile" {
					path = filepath.Join(t.TempDir(), "out")
					signInCheck(t, os.WriteFile(path, []byte(oldTestToken+"\n"), 0o600))
					refresh = func() error { return WriteTokenFile(path, newTestToken) }
				}
				before, want := openedFileInfo(t, path), 1
				if state == "absent" {
					signInCheck(t, os.Remove(path))
					want = 0
				}
				original, calls := createPrivateTokenTemp, 0
				t.Cleanup(func() { createPrivateTokenTemp = original })
				createPrivateTokenTemp = func(dir, pattern string) (*os.File, error) {
					calls++
					if state == "refused" {
						return nil, errors.New("refused")
					}
					return original(dir, pattern)
				}
				if err := refresh(); err != nil || calls != want {
					t.Errorf("got %v after %d private files, want %d", err, calls, want)
				}
				checkTokenFile(t, path, newTestToken)
				if state == "refused" && !sameTestFile(t, before, path) {
					t.Error("expected the same file after the refusal")
				}
			})
		}
	}
}

type tokenFlush struct {
	dir                  string
	token, bound, legacy bool
}

func replaceTokenFlush(t *testing.T, flush func(string) error) {
	t.Helper()
	original := syncTokenFolder
	t.Cleanup(func() { syncTokenFolder = original })
	syncTokenFolder = flush
}

// tokenFlushHome returns a state folder that does not exist yet, without links
// in its path, and records what is on the disk at each flush.
func tokenFlushHome(t *testing.T) (string, *[]tokenFlush) {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	signInCheck(t, err)
	home := filepath.Join(parent, "state")
	t.Setenv("WITSELF_HOME", home)
	flushes := new([]tokenFlush)
	replaceTokenFlush(t, func(dir string) error {
		accounts := filepath.Join(home, "tokens", "accounts")
		raw, err := os.ReadFile(filepath.Join(accounts, "test", "owner.token"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		cfg, err := Load()
		if err != nil {
			return err
		}
		_, bound := cfg.Accounts["test"]
		_, legacyErr := os.Stat(filepath.Join(accounts, "test.token"))
		*flushes = append(*flushes, tokenFlush{dir, string(raw) == newTestToken+"\n", bound, legacyErr == nil})
		return nil
	})
	return home, flushes
}

func wantTokenFlushes(home string, state tokenFlush) []tokenFlush {
	accounts := filepath.Join(home, "tokens", "accounts")
	var want []tokenFlush
	for _, dir := range []string{filepath.Join(accounts, "test"), accounts, filepath.Dir(accounts), home, filepath.Dir(home)} {
		state.dir = dir
		want = append(want, state)
	}
	return want
}

func TestSaveFlushOrder(t *testing.T) {
	home, flushes := tokenFlushHome(t)
	signInCheck(t, Save("test", Account{ID: "acc_new"}, newTestToken))
	want := append(wantTokenFlushes(home, tokenFlush{token: true}), tokenFlush{dir: home, token: true, bound: true})
	if !reflect.DeepEqual(*flushes, want) {
		t.Errorf("flushes\n%+v\nwant\n%+v", *flushes, want)
	}
}

func TestRefreshHostedTokenFlushOrder(t *testing.T) {
	home, flushes := tokenFlushHome(t)
	signInCheck(t, write(&Config{Accounts: map[string]Account{"test": {ID: "acc_old"}}}))
	legacy, err := legacyTokenPath("test")
	signInCheck(t, err)
	signInCheck(t, os.MkdirAll(filepath.Dir(legacy), 0o700))
	signInCheck(t, os.WriteFile(legacy, []byte(oldTestToken+"\n"), 0o600))
	signInCheck(t, RefreshHostedToken("test", "acc_old", newTestToken))
	if want := wantTokenFlushes(home, tokenFlush{token: true, bound: true, legacy: true}); !reflect.DeepEqual(*flushes, want) {
		t.Errorf("flushes\n%+v\nwant\n%+v", *flushes, want)
	}
	if _, err := os.Lstat(legacy); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the old flat file stayed")
	}
}

func TestTokenFolderErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		ignored bool
	}{
		{"none", nil, true},
		{"EIO", syscall.EIO, false},
		{"permission", fs.ErrPermission, true},
		{"unsupported", errors.ErrUnsupported, true},
		{"EINVAL", syscall.EINVAL, true},
	} {
		for _, system := range []string{"linux", "darwin", "windows"} {
			t.Run(system+"/"+tc.name, func(t *testing.T) {
				err := tc.err
				if err != nil {
					err = &fs.PathError{Op: "sync", Path: "folder", Err: err}
				}
				got := tokenFolderError(system, err)
				if tc.ignored || system == "windows" {
					err = nil
				}
				if got != err {
					t.Errorf("got %v, want %v", got, err)
				}
			})
		}
	}
}
