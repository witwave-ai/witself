//go:build !windows

package local

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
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

// A limit on the size of a file stands for a full disk. It counts for a whole
// process, whose other files must not meet it, so a child does the work. Only
// Linux lets a file be shortened above the limit, and shows that nobody did.
func TestTokenFileShortWrite(t *testing.T) {
	if os.Getenv("WITSELF_TEST_SHORT_WRITE_CHILD") == "" {
		exe, err := os.Executable()
		signInCheck(t, err)
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestTokenFileShortWrite$", "-test.v")
		cmd.Env = []string{"WITSELF_TEST_SHORT_WRITE_CHILD=1", "TMPDIR=" + t.TempDir(), "GORACE=atexit_sleep_ms=0"}
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: TestTokenFileShortWrite/output") {
			t.Errorf("the child ended with %v:\n%s", err, out)
		}
		return
	}
	var limit syscall.Rlimit
	signInCheck(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit))
	small := limit
	small.Cur = 4
	for _, writer := range []string{"overwrite", "output"} {
		t.Run(writer, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "token")
			signInCheck(t, os.WriteFile(path, []byte(oldTestToken+"\n"), 0o600))
			replaceTokenFileFlush(t, func(*os.File) error {
				t.Error("flushed a token that is not complete")
				return nil
			})
			write, size := func() error { return WriteTokenFile(path, newTestToken) }, int64(4)
			if writer == "overwrite" {
				write, size = func() error { return overwriteFile(path, []byte(newTestToken+"\n")) }, int64(len(oldTestToken)+1)
			}
			signInCheck(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &small))
			err := write()
			signInCheck(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit))
			if !errors.Is(err, syscall.EFBIG) || errors.Is(err, ErrTokenNotFlushed) {
				t.Errorf("got %v, want the failed write", err)
			}
			if info, err := os.Stat(path); err != nil || info.Size() != size {
				t.Errorf("the file has %d bytes, want %d", info.Size(), size)
			}
		})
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
	before := openedFileInfo(t, elsewhere)
	refreshTestToken(t, path, elsewhere)
	if target, err := os.Readlink(path); err != nil || target != elsewhere {
		t.Error("the refresh replaced the link")
	}
	checkTokenFile(t, elsewhere, newTestToken)
	if !sameTestFile(t, before, elsewhere) {
		t.Error("the refresh replaced the file behind the link")
	}
	if entries, err := os.ReadDir(filepath.Dir(elsewhere)); err != nil || len(entries) != 1 {
		t.Error("the refresh left another file beside the token")
	}
}

// The account gets its binding, because the file holds the token.
func TestOwnerTokenLinkNotFlushed(t *testing.T) {
	for _, command := range []string{"Save", "RefreshHostedToken"} {
		t.Run(command, func(t *testing.T) {
			configTestHome(t)
			path, err := TokenPath("test")
			signInCheck(t, err)
			elsewhere := filepath.Join(t.TempDir(), "elsewhere")
			signInCheck(t, os.MkdirAll(filepath.Dir(path), 0o700))
			signInCheck(t, os.Symlink(elsewhere, path))
			replaceTokenFileFlush(t, func(*os.File) error { return syscall.EIO })
			if command == "Save" {
				err = Save("test", Account{ID: "acc_test"}, newTestToken)
			} else {
				signInCheck(t, write(&Config{Accounts: map[string]Account{"test": {ID: "acc_test"}}}))
				err = RefreshHostedToken("test", "acc_test", newTestToken)
			}
			if !errors.Is(err, ErrTokenNotFlushed) {
				t.Errorf("got %v, want the failed flush", err)
			}
			if _, acct, token, err := Resolve("test"); err != nil || acct.ID != "acc_test" || token != newTestToken {
				t.Error("the account is not usable")
			}
		})
	}
}

// refreshTestToken refreshes the saved token and expects the folder of the
// file that took it to be flushed. Only a new file can be in new folders, so
// the four above follow there.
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
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
		want[0] = filepath.Dir(path)
		for len(want) < 5 {
			want = append(want, filepath.Dir(want[len(want)-1]))
		}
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
	replaceTokenFileFlush(t, func(*os.File) error {
		t.Error("flushed a pipe")
		return nil
	})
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

// Root can recover an account for a person, for example in a container with the
// person's home folder. Another login can show the same only with its groups.
func TestRefreshHostedTokenKeepsOwner(t *testing.T) {
	configTestHome(t)
	signInCheck(t, Save("test", Account{ID: "acc_old"}, oldTestToken))
	path, err := TokenPath("test")
	signInCheck(t, err)
	owner := func() [2]int {
		info, err := os.Lstat(path)
		signInCheck(t, err)
		stat := info.Sys().(*syscall.Stat_t)
		return [2]int{int(stat.Uid), int(stat.Gid)}
	}
	saved := owner()
	if os.Geteuid() == 0 {
		signInCheck(t, os.Chown(path, 1234, 2345))
	} else {
		groups, err := os.Getgroups()
		signInCheck(t, err)
		for _, group := range groups {
			if group != saved[1] && os.Chown(path, -1, group) == nil {
				break
			}
		}
	}
	before := owner()
	if before == saved {
		t.Skip("this login cannot give a file another owner or group")
	}
	refreshTestToken(t, path, path)
	checkTokenFile(t, path, newTestToken)
	if after := owner(); after != before {
		t.Errorf("the token belonged to %v and now belongs to %v", before, after)
	}
}
