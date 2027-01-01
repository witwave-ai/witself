//go:build !windows

package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

// A pipe takes the bytes but refuses the flush. This stands for every failure
// after the creation, which must leave the old token alone.
func TestTokenFileFlushedBeforeRename(t *testing.T) {
	reader, writer, err := os.Pipe()
	signInCheck(t, err)
	t.Cleanup(func() { _ = reader.Close() })
	var refusal syscall.Errno
	if err := writer.Sync(); !errors.As(err, &refusal) {
		t.Fatalf("flushing a pipe returned %v here, so this row proves nothing", err)
	}
	path := filepath.Join(t.TempDir(), "token")
	signInCheck(t, os.WriteFile(path, []byte(oldTestToken+"\n"), 0o600))
	err = writeTokenFile(path, newTestToken,
		func(string, string) (*os.File, error) { return writer, nil },
		func(string, string) error {
			t.Error("renamed a file that was not flushed")
			return nil
		})
	if !errors.Is(err, refusal) {
		t.Errorf("got %v, want the failed flush", err)
	}
	checkTokenFile(t, path, oldTestToken)
}

func TestTokenFolderErrorReturned(t *testing.T) {
	for _, tc := range []struct {
		command string
		flushes int
	}{{"Save", 6}, {"RefreshHostedToken", 5}} {
		for failed := 1; failed <= tc.flushes; failed++ {
			t.Run(fmt.Sprintf("%s/flush-%d", tc.command, failed), func(t *testing.T) {
				home := configTestHome(t)
				legacy := filepath.Join(home, "tokens", "accounts", "test.token")
				if tc.command == "RefreshHostedToken" {
					signInCheck(t, write(&Config{Accounts: map[string]Account{"test": {ID: "acc_test"}}}))
					signInCheck(t, os.MkdirAll(filepath.Dir(legacy), 0o700))
					signInCheck(t, os.WriteFile(legacy, []byte(oldTestToken+"\n"), 0o600))
				}
				calls := 0
				replaceTokenFlush(t, func(string) error {
					if calls++; calls == failed {
						return syscall.EIO
					}
					return nil
				})
				var err error
				if tc.command == "Save" {
					err = Save("test", Account{ID: "acc_test"}, newTestToken)
				} else {
					err = RefreshHostedToken("test", "acc_test", newTestToken)
				}
				if !errors.Is(err, syscall.EIO) || calls != failed {
					t.Errorf("got %v after %d flushes, want the failure of flush %d", err, calls, failed)
				}
				cfg, err := Load()
				signInCheck(t, err)
				if _, bound := cfg.Accounts["test"]; tc.command == "Save" && bound != (failed == tc.flushes) {
					t.Error("the binding does not match the flushes before it")
				}
				if _, err := os.Stat(legacy); tc.command == "RefreshHostedToken" && err != nil {
					t.Error("a failed flush removed the old flat file")
				}
			})
		}
	}
}

func TestRefreshHostedTokenKeepsLink(t *testing.T) {
	configTestHome(t)
	signInCheck(t, Save("test", Account{ID: "acc_old"}, oldTestToken))
	path, err := TokenPath("test")
	signInCheck(t, err)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	signInCheck(t, os.Rename(path, elsewhere))
	signInCheck(t, os.Symlink(elsewhere, path))
	signInCheck(t, RefreshHostedToken("test", "acc_old", newTestToken))
	if target, err := os.Readlink(path); err != nil || target != elsewhere {
		t.Error("the refresh replaced the link")
	}
	checkTokenFile(t, elsewhere, newTestToken)
}

// refreshTestToken refreshes the saved token and expects the folder of the
// file that took it to be flushed first, then the four above the account's.
func refreshTestToken(t *testing.T, path, file string) {
	t.Helper()
	var got []string
	replaceTokenFlush(t, func(dir string) error {
		got = append(got, dir)
		return nil
	})
	if err := RefreshHostedToken("test", "acc_old", newTestToken); err != nil {
		t.Errorf("the refresh failed: %v", err)
	}
	folder, err := filepath.EvalSymlinks(filepath.Dir(file))
	signInCheck(t, err)
	want := []string{folder}
	for dir := filepath.Dir(filepath.Dir(path)); len(want) < 5; dir = filepath.Dir(dir) {
		want = append(want, dir)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("flushed %q, want %q", got, want)
	}
}

func TestRefreshHostedTokenIntoNamedPipe(t *testing.T) {
	configTestHome(t)
	signInCheck(t, Save("test", Account{ID: "acc_old"}, oldTestToken))
	path, err := TokenPath("test")
	signInCheck(t, err)
	signInCheck(t, os.Remove(path))
	signInCheck(t, syscall.Mkfifo(path, 0o600))
	// Opened for both directions, so neither side waits for the other.
	pipe, err := os.OpenFile(path, os.O_RDWR, 0)
	signInCheck(t, err)
	t.Cleanup(func() { _ = pipe.Close() })
	refreshTestToken(t, path, path)
	// Reading would wait for ever if the token went anywhere else.
	if info, err := os.Lstat(path); err != nil || info.Mode().Type() != os.ModeNamedPipe {
		t.Fatal("the pipe was replaced")
	}
	raw := make([]byte, 1024)
	n, err := pipe.Read(raw)
	if err != nil || string(raw[:n]) != newTestToken+"\n" {
		t.Error("the reader of the pipe did not get the token")
	}
}

func TestRefreshHostedTokenThroughDanglingLink(t *testing.T) {
	for _, folder := range []string{"open", "closed"} {
		t.Run(folder, func(t *testing.T) {
			configTestHome(t)
			signInCheck(t, Save("test", Account{ID: "acc_old"}, oldTestToken))
			path, err := TokenPath("test")
			signInCheck(t, err)
			elsewhere := filepath.Join(t.TempDir(), "elsewhere")
			signInCheck(t, os.Remove(path))
			signInCheck(t, os.Symlink(elsewhere, path))
			if folder == "closed" {
				if os.Geteuid() == 0 {
					t.Skip("root writes into a closed folder")
				}
				signInCheck(t, os.Chmod(filepath.Dir(path), 0o500))
				t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o700) })
			}
			refreshTestToken(t, path, elsewhere)
			if target, err := os.Readlink(path); err != nil || target != elsewhere {
				t.Error("the refresh replaced the link")
			}
			checkTokenFile(t, elsewhere, newTestToken)
		})
	}
}

func TestRefreshHostedTokenReplacesProtectedFile(t *testing.T) {
	configTestHome(t)
	signInCheck(t, Save("test", Account{ID: "acc_old"}, oldTestToken))
	path, err := TokenPath("test")
	signInCheck(t, err)
	signInCheck(t, os.Chmod(path, 0o400))
	refreshTestToken(t, path, path)
	checkTokenFile(t, path, newTestToken)
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Error("the recovered token is not an ordinary private file")
	}
}
