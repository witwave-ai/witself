//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"golang.org/x/sys/unix"
)

func TestTokenOutputRefusesLinkToSavedAccount(t *testing.T) {
	for _, command := range []string{"auth login", "account create", "operator create"} {
		for _, link := range []string{"existing", "dangling"} {
			t.Run(strings.ReplaceAll(command, " ", "-")+"/"+link, func(t *testing.T) {
				s := newTokenOutputServer(t)
				target := saveOutputAccount(t)
				if link == "dangling" {
					target = filepath.Join(filepath.Dir(target), "new.token")
				}
				out := filepath.Join(t.TempDir(), "out")
				liMust(t, os.Symlink(target, out))
				checkSavedOutputRefused(t, s, command, "other", out)
			})
		}
	}
}

func TestTokenOutputLinkChangesDuringAnswer(t *testing.T) {
	for _, command := range []string{"auth login", "account create", "operator create"} {
		t.Run(strings.ReplaceAll(command, " ", "-"), func(t *testing.T) {
			s := newTokenOutputServer(t)
			saved := saveOutputAccount(t)
			out := filepath.Join(t.TempDir(), "out")
			liMust(t, os.Symlink(filepath.Join(t.TempDir(), "independent"), out))
			s.answering = func() {
				if os.Remove(out) != nil || os.Symlink(saved, out) != nil {
					t.Error("could not turn the link")
				}
			}
			stdout, stderr, code := s.run(t, command, out)
			want := accountCreateTestOperatorToken + "\n"
			if command == "account create" {
				want = "" // Saved under its own name by now.
			}
			if code != 1 || stdout != want || strings.Contains(stderr, accountCreateTestOperatorToken) ||
				!strings.Contains(stderr, "witself: writing "+out+": the output path changed while creating the token") {
				t.Errorf("exit %d, stdout of %d bytes", code, len(stdout))
			}
			checkOutputToken(t, saved, savedTestToken)
		})
	}
}

func TestTokenOutputFollowsIndependentLink(t *testing.T) {
	for _, link := range []string{"existing", "dangling"} {
		t.Run(link, func(t *testing.T) {
			s := newTokenOutputServer(t)
			target := filepath.Join(t.TempDir(), "target")
			if link == "existing" {
				liMust(t, os.WriteFile(target, []byte(savedTestToken+"\n"), 0o600))
			}
			out := filepath.Join(t.TempDir(), "out")
			liMust(t, os.Symlink(target, out))
			if _, _, code := s.run(t, "auth login", out); code != 0 {
				t.Errorf("exit %d", code)
			}
			if got, err := os.Readlink(out); err != nil || got != target {
				t.Error("the output link was replaced")
			}
			checkOutputToken(t, target, accountCreateTestOperatorToken)
		})
	}
}

// The system finds nothing behind a folder that is missing, while cleaning the
// path would lead to a file that nobody named. Windows cleans every path.
func TestTokenOutputBehindMissingFolder(t *testing.T) {
	for _, form := range []string{"path", "link"} {
		t.Run(form, func(t *testing.T) {
			s := newTokenOutputServer(t)
			dir := t.TempDir()
			result := filepath.Join(dir, "result")
			liMust(t, os.WriteFile(result, []byte(savedTestToken+"\n"), 0o600))
			out := dir + "/missing/../result"
			if form == "link" {
				link := filepath.Join(t.TempDir(), "link")
				liMust(t, os.Symlink(out, link))
				out = link
			}
			stdout, stderr, code := s.run(t, "auth login", out)
			want, requests := "", int32(0)
			if form == "link" { // Only the write can say what a link to nothing gives.
				want, requests = accountCreateTestOperatorToken+"\n", 1
			}
			if code != 1 || stdout != want || s.requests.Load() != requests || strings.Contains(stderr, "wrote") {
				t.Errorf("exit %d, stdout of %d bytes, %d requests", code, len(stdout), s.requests.Load())
			}
			checkOutputToken(t, result, savedTestToken)
		})
	}
}

func TestTokenOutputInClosedFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a closed folder")
	}
	s := newTokenOutputServer(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	liMust(t, os.WriteFile(out, []byte(savedTestToken+"\n"), 0o600))
	liMust(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if stdout, _, code := s.run(t, "auth login", out); code != 0 || stdout != "" {
		t.Errorf("exit %d and stdout of %d bytes", code, len(stdout))
	}
	checkOutputToken(t, out, accountCreateTestOperatorToken)
	requests := s.requests.Load()
	if stdout, _, code := s.run(t, "auth login", filepath.Join(dir, "new")); code != 1 || stdout != "" || s.requests.Load() != requests {
		t.Errorf("new file: exit %d and stdout of %d bytes, want a refusal before the request", code, len(stdout))
	}
}

func TestTokenCreateDashInClosedFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a closed folder")
	}
	s := newTokenOutputServer(t)
	dir := t.TempDir()
	liMust(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	t.Chdir(dir)
	if stdout, _, code := s.run(t, "token create --operator", "-"); code != 0 || stdout != accountCreateTestOperatorToken+"\n" {
		t.Errorf("exit %d and stdout of %d bytes, want the token", code, len(stdout))
	}
}

// Who reads the file by another name or as its group still does.
func TestTokenOutputKeepsModeAndHardLink(t *testing.T) {
	s := newTokenOutputServer(t)
	dir := t.TempDir()
	out, second := filepath.Join(dir, "out"), filepath.Join(dir, "second")
	liMust(t, os.WriteFile(out, []byte(savedTestToken+"\n"), 0o600))
	liMust(t, os.Chmod(out, 0o640))
	liMust(t, os.Link(out, second))
	if stdout, _, code := s.run(t, "auth login", out); code != 0 || stdout != "" {
		t.Errorf("exit %d and stdout of %d bytes", code, len(stdout))
	}
	for _, path := range []string{out, second} {
		checkOutputToken(t, path, accountCreateTestOperatorToken)
		info, err := os.Stat(path)
		liMust(t, err)
		if stat, ok := info.Sys().(*syscall.Stat_t); info.Mode().Perm() != 0o640 || !ok || stat.Nlink != 2 {
			t.Errorf("%s has mode %v, or lost its other name", filepath.Base(path), info.Mode())
		}
	}
}

func TestTokenOutputNewFileIsPrivate(t *testing.T) {
	s := newTokenOutputServer(t)
	out := filepath.Join(t.TempDir(), "out")
	if stdout, _, code := s.run(t, "auth login", out); code != 0 || stdout != "" {
		t.Errorf("exit %d and stdout of %d bytes", code, len(stdout))
	}
	checkOutputToken(t, out, accountCreateTestOperatorToken)
	if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0o600 {
		t.Error("the new file is not private")
	}
}

// The reader waits since before the command. If the command opened the pipe
// before it has the token, the first read would end with nothing.
func TestTokenOutputIntoNamedPipe(t *testing.T) {
	for _, command := range []string{"auth login", "operator create", "account create", "token create --operator", "token create --agent agt_fresh"} {
		t.Run(strings.ReplaceAll(command, " ", "-"), func(t *testing.T) {
			s := newTokenOutputServer(t)
			out := filepath.Join(t.TempDir(), "pipe")
			liMust(t, unix.Mkfifo(out, 0o600))
			reads := make(chan string, 100)
			go func() {
				for range cap(reads) {
					raw, err := os.ReadFile(out)
					reads <- string(raw)
					if err != nil || len(raw) > 0 {
						return
					}
				}
			}()
			if stdout, _, code := s.run(t, command, out); code != 0 || stdout != "" {
				t.Fatalf("exit %d and stdout of %d bytes", code, len(stdout))
			}
			if info, err := os.Lstat(out); err != nil || info.Mode().Type() != os.ModeNamedPipe {
				t.Fatal("the pipe was replaced")
			}
			if got := <-reads; got != accountCreateTestOperatorToken+"\n" {
				t.Errorf("the reader of the pipe got %d bytes, want exactly the token", len(got))
			}
		})
	}
}

// The folders and the settings are the ones of an older version or of an
// administrator, and only the signup asks for their modes.
func TestAccountCreateUnsafeStorageAdvice(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode, want os.FileMode
	}{
		{"config.json", 0o644, 0o600},
		{"tokens", 0o755, 0o700},
		{"tokens/accounts", 0o755, 0o700},
		{"tokens/accounts/default", 0o755, 0o700},
	} {
		t.Run(strings.ReplaceAll(tc.name, "/", "-"), func(t *testing.T) {
			s := newTokenOutputServer(t)
			path := filepath.Join(s.home, tc.name)
			if tc.name == "config.json" {
				liMust(t, os.WriteFile(path, []byte("{}"), tc.want))
			} else {
				liMust(t, os.MkdirAll(path, tc.want))
			}
			liMust(t, os.Chmod(path, tc.mode))
			args := accountCreateTestArgs(s.url, "invite-private")
			stdout, stderr, code := capturePlanCLI(t, func() int { return accountCreate(args) })
			if code != 1 || stdout != "" || !strings.HasSuffix(stderr, "witself: saving local account: "+local.ErrAccountProvisionJournalUnsafe.Error()+
				"\n    in the folder "+s.home+", config.json needs mode 0600, and the folders tokens, tokens/accounts and tokens/accounts/default mode 0700\n"+
				"    change that, and the same account create command finishes the signup\n") {
				t.Errorf("exit %d, unexpected messages:\n%s", code, stderr)
			}
			liMust(t, os.Chmod(path, tc.want))
			if _, stderr, code := capturePlanCLI(t, func() int { return accountCreate(args) }); code != 0 {
				t.Errorf("exit %d after the advice:\n%s", code, stderr)
			}
			assertAccountCreateSaved(t, s.home)
		})
	}
}
