//go:build !windows

package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
