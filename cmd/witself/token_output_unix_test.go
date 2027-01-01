//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
			if code != 1 || stdout != accountCreateTestOperatorToken+"\n" || strings.Contains(stderr, "wrote") {
				t.Errorf("exit %d and stdout of %d bytes, want exit 1 and the token once", code, len(stdout))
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
}

func TestTokenOutputKeepsProtectedFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a protected file")
	}
	s := newTokenOutputServer(t)
	out := filepath.Join(t.TempDir(), "out")
	liMust(t, os.WriteFile(out, []byte(savedTestToken+"\n"), 0o400))
	stdout, _, code := s.run(t, "auth login", out)
	if code != 1 || stdout != accountCreateTestOperatorToken+"\n" {
		t.Errorf("exit %d and stdout of %d bytes, want exit 1 and the token once", code, len(stdout))
	}
	checkOutputToken(t, out, savedTestToken)
}

func TestTokenOutputIntoNamedPipe(t *testing.T) {
	s := newTokenOutputServer(t)
	out := filepath.Join(t.TempDir(), "pipe")
	liMust(t, unix.Mkfifo(out, 0o600))
	// Opened for both directions, so neither side waits for the other.
	pipe, err := os.OpenFile(out, os.O_RDWR, 0)
	liMust(t, err)
	t.Cleanup(func() { _ = pipe.Close() })
	if stdout, _, code := s.run(t, "auth login", out); code != 0 || stdout != "" {
		t.Fatalf("exit %d and stdout of %d bytes", code, len(stdout))
	}
	// Reading would wait for ever if the token went anywhere else.
	if info, err := os.Lstat(out); err != nil || info.Mode().Type() != os.ModeNamedPipe {
		t.Fatal("the pipe was replaced")
	}
	raw := make([]byte, 1024)
	n, err := pipe.Read(raw)
	if err != nil || string(raw[:n]) != accountCreateTestOperatorToken+"\n" {
		t.Error("the reader of the pipe did not get the token")
	}
}
