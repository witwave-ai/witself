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

// A folder can take a new file and forbid to remove or rename one. The next
// reader of the folder must not find the token there.
func TestRefusedRenameLeavesNoToken(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a closed folder")
	}
	dir, refusal := t.TempDir(), errors.New("refused")
	err := writeTokenFile(filepath.Join(dir, "token"), newTestToken, os.CreateTemp, func(tmp, _ string) error {
		checkTokenFile(t, tmp, newTestToken)
		if runtime.GOOS == "windows" { // An open file without the right to delete it.
			file, err := os.Open(tmp)
			signInCheck(t, err)
			t.Cleanup(func() { _ = file.Close() })
		} else {
			signInCheck(t, os.Chmod(dir, 0o500))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		}
		return refusal
	})
	if !errors.Is(err, refusal) {
		t.Errorf("got %v, want the refusal", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the temporary file was removed here, so this row proves nothing: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, entries[0].Name())); err != nil || len(raw) != 0 {
		t.Errorf("the temporary file holds %d bytes", len(raw))
	}
}

func TestWriteTokenFile(t *testing.T) {
	for _, state := range []string{"existing", "absent"} {
		t.Run(state, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out")
			var before os.FileInfo
			if state == "existing" {
				signInCheck(t, os.WriteFile(path, []byte(oldTestToken+"\n"), 0o600))
				before = openedFileInfo(t, path)
			}
			signInCheck(t, WriteTokenFile(path, newTestToken))
			checkTokenFile(t, path, newTestToken)
			if before != nil && !sameTestFile(t, before, path) {
				t.Error("another file took the place of the output")
			}
			info, err := os.Stat(path)
			if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Error("the output is not private")
			}
			if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
				t.Error("left another file beside the output")
			}
		})
	}
	t.Run("folder", func(t *testing.T) {
		if err := WriteTokenFile(t.TempDir(), newTestToken); err == nil || errors.Is(err, ErrTokenNotFlushed) {
			t.Errorf("got %v, want the refused write", err)
		}
	})
}

func replaceTokenFileFlush(t *testing.T, flush func(*os.File) error) {
	t.Helper()
	original := syncTokenFile
	t.Cleanup(func() { syncTokenFile = original })
	syncTokenFile = flush
}

func TestTokenFileFlushFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		reported bool
		held     bool // the error says that the file holds the token
	}{
		{"none", nil, false, false},
		{"EIO", syscall.EIO, true, true},
		{"ENOSPC", syscall.ENOSPC, true, false}, // The write did not fit.
		{"EDQUOT", syscall.EDQUOT, true, false},
		{"windows_handle_full", syscall.Errno(39), true, runtime.GOOS != "windows"}, // Other errors elsewhere.
		{"windows_disk_full", syscall.Errno(112), true, runtime.GOOS != "windows"},
		{"windows_quota", syscall.Errno(1295), true, runtime.GOOS != "windows"},
		{"permission", fs.ErrPermission, false, false},
		{"unsupported", errors.ErrUnsupported, false, false},
		{"EINVAL", syscall.EINVAL, false, false},
	} {
		for _, writer := range []string{"output", "overwrite"} {
			t.Run(tc.name+"/"+writer, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "out")
				signInCheck(t, os.WriteFile(path, []byte(oldTestToken+"\n"), 0o600))
				flushes := 0
				replaceTokenFileFlush(t, func(file *os.File) error {
					flushes++
					checkTokenFile(t, file.Name(), newTestToken)
					if tc.err == nil {
						return nil
					}
					return &fs.PathError{Op: "sync", Path: file.Name(), Err: tc.err}
				})
				write := func() error { return WriteTokenFile(path, newTestToken) }
				if writer == "overwrite" {
					write = func() error { return overwriteFile(path, []byte(newTestToken+"\n")) }
				}
				err := write()
				if (err != nil) != tc.reported || tc.reported && !errors.Is(err, tc.err) || errors.Is(err, ErrTokenNotFlushed) != tc.held {
					t.Errorf("got %v", err)
				}
				if flushes != 1 {
					t.Errorf("flushed the file %d times, want once", flushes)
				}
				checkTokenFile(t, path, newTestToken)
			})
		}
	}
}

// Only Windows gives the two functions different results. Elsewhere this row
// can ask which one made the temporary file, and nothing about access lists.
func TestTokenFileTemporaryFunction(t *testing.T) {
	for _, state := range []string{"existing", "refused", "absent"} {
		t.Run(state, func(t *testing.T) {
			configTestHome(t)
			signInCheck(t, Save("test", Account{ID: "acc_old"}, oldTestToken))
			path, err := TokenPath("test")
			signInCheck(t, err)
			before, want := openedFileInfo(t, path), 1
			if state == "absent" {
				signInCheck(t, os.Remove(path))
				if runtime.GOOS != "windows" {
					want = 0 // The ordinary temporary file is private there.
				}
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
			if err := RefreshHostedToken("test", "acc_old", newTestToken); err != nil || calls != want {
				t.Errorf("got %v after %d private files, want %d", err, calls, want)
			}
			checkTokenFile(t, path, newTestToken)
			if state == "refused" && !sameTestFile(t, before, path) {
				t.Error("expected the same file after the refusal")
			}
		})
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

// Everybody reads the new token by then. An error would make the command print
// a second copy of it, and would leave a name that is taken and has no binding.
func TestTokenFolderNotFlushed(t *testing.T) {
	for _, command := range []string{"WriteTokenFile", "Save", "RefreshHostedToken"} {
		t.Run(command, func(t *testing.T) {
			home := configTestHome(t)
			path, err := TokenPath("test")
			signInCheck(t, err)
			legacy, err := legacyTokenPath("test")
			signInCheck(t, err)
			flushes, want := 0, 6
			replaceTokenFlush(t, func(string) error {
				flushes++
				return syscall.EIO
			})
			switch command {
			case "WriteTokenFile":
				path, want = filepath.Join(home, "out"), 1
				err = WriteTokenFile(path, newTestToken)
			case "Save":
				err = Save("test", Account{ID: "acc_test"}, newTestToken)
			default:
				want = 5
				signInCheck(t, write(&Config{Accounts: map[string]Account{"test": {ID: "acc_test"}}}))
				signInCheck(t, os.MkdirAll(filepath.Dir(legacy), 0o700))
				signInCheck(t, os.WriteFile(legacy, []byte(oldTestToken+"\n"), 0o600))
				err = RefreshHostedToken("test", "acc_test", newTestToken)
			}
			if err != nil || flushes != want {
				t.Errorf("got %v after %d flushes, want none after %d", err, flushes, want)
			}
			checkTokenFile(t, path, newTestToken)
			if cfg, err := Load(); err != nil || command != "WriteTokenFile" && cfg.Accounts["test"].ID != "acc_test" {
				t.Error("the account has no binding")
			}
			if _, err := os.Lstat(legacy); !errors.Is(err, fs.ErrNotExist) {
				t.Error("the old flat file stayed")
			}
		})
	}
}
