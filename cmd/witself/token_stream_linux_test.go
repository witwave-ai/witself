//go:build linux

package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
)

// /dev/stdin follows descriptor zero, regardless of the value of os.Stdin.
func pipedTokenPath(t *testing.T, stdin bool, value string) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	_, err = fmt.Fprintln(writer, value)
	if closeErr := writer.Close(); err != nil || closeErr != nil {
		t.Fatal("could not fill pipe")
	}
	if !stdin {
		return fmt.Sprintf("/dev/fd/%d", reader.Fd())
	}
	original, err := unix.Dup(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Dup3(original, 0, 0); err != nil {
			t.Error(err)
		}
		_ = unix.Close(original)
	})
	if err := unix.Dup3(int(reader.Fd()), 0, 0); err != nil {
		t.Fatal(err)
	}
	return "/dev/stdin"
}

func TestPipedTokenFile(t *testing.T) {
	const id = connectionRouteID
	for _, tc := range []struct {
		command string
		flags   string
	}{
		{"auth login", ""},
		{"realm email-alias request", "--realm " + hostedOperatorRealm + " --alias acme --account-id " + id},
		{"realm email-alias list", "--realm " + hostedOperatorRealm + " --account-id " + id},
		{"email-domain request", "--domain agents.example.org --account-id " + id},
		{"email-domain list", "--account-id " + id},
		{"account close", "--account " + id + " --yes"},
		{"account adopt", "--name adopted --id " + id},
		{"self show", ""},
		{"account events", ""},
	} {
		for _, source := range []string{"fd", "stdin"} {
			t.Run(tc.command+"/"+source, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				connectionRouteTestHome(t, nil)
				value := rand.Text()
				path := pipedTokenPath(t, source == "stdin", value)
				var authenticated atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/directory/" + id:
						_ = json.NewEncoder(w).Encode(map[string]any{"cell": map[string]string{"endpoint": "http://" + r.Host}})
						return
					case "/v1/auth/bootstrap":
						var body map[string]string
						if json.NewDecoder(r.Body).Decode(&body) != nil || body["bootstrap_token"] != value {
							t.Error("bootstrap request did not carry the piped credential")
						}
					default:
						if r.Header.Get("Authorization") != "Bearer "+value {
							t.Error("request did not carry the piped credential")
						}
					}
					authenticated.Add(1)
					switch r.URL.Path {
					case "/v1/auth/bootstrap":
						_ = json.NewEncoder(w).Encode(map[string]string{"operator_token": rand.Text()})
					case "/v1/self":
						_, _ = w.Write([]byte(`{"identity":{"realm_name":"default","agent_name":"worker"}}`))
					case "/v1/account":
						_, _ = fmt.Fprintf(w, `{"account":{"id":%q}}`, id)
					case "/v1/accounts/" + id + ":close":
						_, _ = fmt.Fprintf(w, `{"schema_version":"witself.v0","account_id":%q,"status":"closed"}`, id)
					default:
						_, _ = w.Write([]byte("{}"))
					}
				}))
				t.Cleanup(server.Close)
				flag := "--token-file"
				if tc.command == "auth login" {
					flag = "--bootstrap-token-file"
				}
				args := append(strings.Fields(tc.command+" "+tc.flags), "--endpoint", server.URL, flag, path)
				_, _, code := capturePlanCLI(t, func() int { return run(args) })
				if code != 0 || authenticated.Load() != 1 {
					t.Errorf("piped input failed, exit %d, authenticated requests %d", code, authenticated.Load())
				}
			})
		}
	}
}

func TestSavedTokenStreamControls(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Dir(connectionRouteTestHome(t, nil))
	file, err := os.CreateTemp(dir, "saved")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if _, err := file.WriteString(rand.Text()); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{fmt.Sprintf("/dev/fd/%d", file.Fd()), dir, fifo} {
		owner, err := savedTokenOwner(path)
		if err != nil || owner != connectionRouteAccount {
			t.Fatal("a resolvable saved path lost its owner")
		}
		_, stderr, code := capturePlanCLI(t, func() int {
			return authLogin([]string{"--endpoint", "http://127.0.0.1:1", "--bootstrap-token-file", path})
		})
		if code != 1 || !strings.Contains(stderr, "belongs to --account "+connectionRouteAccount) {
			t.Error("saved path was not refused before reading")
		}
	}
}

// The program that holds the descriptor reads the token through it, so the
// file behind it must not be replaced by another one.
func TestTokenOutputIntoDescriptor(t *testing.T) {
	for _, mode := range []string{"named", "deleted", "link", "folder-link", "double-slash"} {
		t.Run(mode, func(t *testing.T) {
			s := newTokenOutputServer(t)
			file, err := os.CreateTemp(t.TempDir(), "held")
			liMust(t, err)
			t.Cleanup(func() { _ = file.Close() })
			out := fmt.Sprintf("/dev/fd/%d", file.Fd())
			link := filepath.Join(t.TempDir(), "link")
			switch mode {
			case "deleted":
				liMust(t, os.Remove(file.Name()))
				fallthrough
			case "link":
				liMust(t, os.Symlink(out, link))
				out = link
			case "folder-link":
				liMust(t, os.Symlink(filepath.Dir(out), link))
				out = filepath.Join(link, filepath.Base(out))
			case "double-slash":
				out = "/" + out
			}
			if stdout, _, code := s.run(t, "auth login", out); code != 0 || stdout != "" {
				t.Errorf("exit %d and stdout of %d bytes", code, len(stdout))
			}
			raw := make([]byte, 1024)
			n, _ := file.ReadAt(raw, 0)
			if string(raw[:n]) != accountCreateTestOperatorToken+"\n" {
				t.Error("the open file did not get the token")
			}
		})
	}
}

// A program that waits for the file reads it at the first close after writing.
func TestTokenOutputCheckWakesNobody(t *testing.T) {
	s := newTokenOutputServer(t)
	s.refusing = true
	dir := t.TempDir()
	old := filepath.Join(dir, "old")
	liMust(t, os.WriteFile(old, []byte(savedTestToken+"\n"), 0o600))
	watch, err := unix.InotifyInit1(unix.IN_NONBLOCK)
	liMust(t, err)
	t.Cleanup(func() { _ = unix.Close(watch) })
	_, err = unix.InotifyAddWatch(watch, dir, unix.IN_CLOSE_WRITE|unix.IN_CREATE|unix.IN_DELETE)
	liMust(t, err)
	for _, out := range []string{old, filepath.Join(dir, "new")} {
		if _, _, code := s.run(t, "auth login", out); code != 1 {
			t.Errorf("exit %d", code)
		}
		if n, err := unix.Read(watch, make([]byte, 4096)); err != unix.EAGAIN {
			t.Errorf("%s: an event of %d bytes, error %v", filepath.Base(out), n, err)
		}
	}
}
