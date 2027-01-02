package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/local"
)

const savedTestToken = "synthetic-saved-token-of-another-account"

// tokenOutputServer issues the same made-up credential to every command that
// receives one only once.
type tokenOutputServer struct {
	url, home, input string
	requests         atomic.Int32
	answering        func() // runs just before the answer with the credential
	refusing         bool   // answers the request for a credential with an error
}

func newTokenOutputServer(t *testing.T) *tokenOutputServer {
	t.Helper()
	s := &tokenOutputServer{home: privateAccountCreateTestHome(t)}
	for _, name := range []string{"HOME", "DSH_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	for _, name := range []string{"WITSELF_ENDPOINT", "WITSELF_TOKEN_FILE", "WITSELF_TOKEN", "WITSELF_CONTROL_PLANE"} {
		t.Setenv(name, "")
	}
	s.input = filepath.Join(t.TempDir(), "input")
	liMust(t, os.WriteFile(s.input, []byte("synthetic-input"), 0o600))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if r.URL.Path == "/v1/accounts" {
			var body struct {
				ProvisionID string `json:"provision_id"`
				Email       string `json:"email"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error("could not decode signup")
			}
			writeAccountCreateTestResponse(w, s.url, body.ProvisionID, body.Email, 1)
			return
		}
		if s.refusing {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if s.answering != nil {
			s.answering()
		}
		reply := map[string]any{"operator_id": accountCreateTestOperatorID, "operator_token": accountCreateTestOperatorToken}
		switch r.URL.Path {
		case "/v1/auth/bootstrap":
		case "/v1/operators":
			reply["operator"] = map[string]any{"id": accountCreateTestOperatorID, "display_name": "spare", "tokens": []any{map[string]string{"id": "tok_created"}}}
		case "/v1/operators/self/tokens":
			reply["token_id"] = "tok_created"
		case "/v1/agents/agt_fresh/tokens":
			reply = map[string]any{"agent_token": accountCreateTestOperatorToken, "token_id": "tok_created", "agent_name": "fresh"}
		default:
			t.Error("unexpected request")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

// run executes one of the commands. The name is the command line as a refusal
// repeats it; "token create" is completed by --operator or --agent.
func (s *tokenOutputServer) run(t *testing.T, command, out string) (stdout, stderr string, code int) {
	t.Helper()
	args := strings.Fields(command)
	switch command {
	case "auth login":
		args = append(args, "--endpoint", s.url, "--bootstrap-token-file", s.input)
	case "account create":
		args = append(args, accountCreateTestArgs(s.url, "invite-private")...)
	default:
		args = append(args, "--endpoint", s.url, "--token-file", s.input)
		if command == "operator create" {
			args = append(args, "--name", "spare")
		}
	}
	return capturePlanCLI(t, func() int { return run(append(args, "--out", out)) })
}

func checkOutputToken(t *testing.T, path, want string) {
	t.Helper()
	if raw, err := os.ReadFile(path); err != nil || string(raw) != want+"\n" {
		t.Errorf("%s does not hold exactly the expected token", filepath.Base(path))
	}
}

// The caller can hold the file open, as Python's NamedTemporaryFile does, and
// read the token through its own handle.
func TestTokenOutputWrittenInPlace(t *testing.T) {
	const wrote = "wrote operator token to OUT\n"
	for _, tc := range []struct{ name, command, stderr string }{
		{"login", "auth login", "logged in as operator " + accountCreateTestOperatorID + "\n" + wrote},
		{"operator", "operator create", "created operator " + accountCreateTestOperatorID + " (spare), token tok_created\n" + wrote},
		{"token-operator", "token create --operator", "created operator token tok_created\nwrote operator token for " + accountCreateTestOperatorID + " to OUT\n"},
		{"token-agent", "token create --agent agt_fresh", "created agent token tok_created\nwrote agent token for fresh to OUT\n"},
		{"signup", "account create", "account " + accountCreateTestAccountID + " created on cell civo-dev-usw1-1 (URL)\n" +
			"logged in as operator " + accountCreateTestOperatorID + "\nsaved locally as \"default\"\n" + wrote +
			"account is pending — activation required before use\nnext: witself account status\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTokenOutputServer(t)
			out := filepath.Join(t.TempDir(), "out")
			liMust(t, os.WriteFile(out, []byte(savedTestToken+"\n"), 0o644))
			reader, err := os.Open(out)
			liMust(t, err)
			t.Cleanup(func() { _ = reader.Close() })
			before, err := reader.Stat()
			liMust(t, err)
			stdout, stderr, code := s.run(t, tc.command, out)
			want := strings.NewReplacer("OUT", out, "URL", s.url).Replace(tc.stderr)
			if code != 0 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout of %d bytes, stderr\n%s\nwant\n%s", code, len(stdout), stderr, want)
			}
			if raw, err := io.ReadAll(reader); err != nil || string(raw) != accountCreateTestOperatorToken+"\n" {
				t.Error("the program that holds the file open did not read the token")
			}
			checkOutputToken(t, out, accountCreateTestOperatorToken)
			if info, err := os.Stat(out); err != nil || info.Mode() != before.Mode() {
				t.Error("the file did not keep its mode")
			}
			if entries, err := os.ReadDir(filepath.Dir(out)); err != nil || len(entries) != 1 {
				t.Error("left another file beside the output")
			}
		})
	}
}

// On Linux --out /dev/stdout does the same with the log that stdout goes to. The
// first message moves the position of the log behind the place of the token.
func TestAuthLoginOutputIntoItsOwnLog(t *testing.T) {
	s := newTokenOutputServer(t)
	path := filepath.Join(t.TempDir(), "log")
	log, err := os.Create(path)
	liMust(t, err)
	t.Cleanup(func() { _ = log.Close() })
	_, err = log.WriteString("step 1: signing in\n")
	liMust(t, err)
	if _, _, code := capturePlanCLI(t, func() int {
		os.Stderr = log
		return run([]string{"auth", "login", "--endpoint", s.url, "--bootstrap-token-file", s.input, "--out", path})
	}); code != 0 {
		t.Errorf("exit %d", code)
	}
	if raw, err := os.ReadFile(path); err != nil || !strings.HasPrefix(string(raw), accountCreateTestOperatorToken+"\n") ||
		!strings.HasSuffix(string(raw), "wrote operator token to "+path+"\n") {
		t.Error("the log does not hold the whole token and the last message")
	}
}

// The signup makes these two folders itself before it writes the file.
func TestAccountCreateOutputInNewStateFolder(t *testing.T) {
	for _, tc := range []struct {
		command, path string
		made          bool
	}{
		{"account create", "out", true},
		{"account create", "tokens/out", true},
		{"account create", "other/out", false},
		{"auth login", "out", false},
	} {
		t.Run(strings.NewReplacer(" ", "-", "/", "-").Replace(tc.command+" "+tc.path), func(t *testing.T) {
			s := newTokenOutputServer(t)
			home := filepath.Join(s.home, "state")
			t.Setenv("WITSELF_HOME", home)
			out := filepath.Join(home, tc.path)
			stdout, stderr, code := s.run(t, tc.command, out)
			if tc.made {
				if code != 0 || stdout != "" {
					t.Errorf("exit %d, stdout of %d bytes, stderr\n%s", code, len(stdout), stderr)
				}
				checkOutputToken(t, out, accountCreateTestOperatorToken)
				return
			}
			if _, err := os.Lstat(home); code != 1 || stdout != "" || s.requests.Load() != 0 || !errors.Is(err, os.ErrNotExist) ||
				!strings.HasPrefix(stderr, "witself: --out cannot be written, so nothing was created in this run: ") {
				t.Errorf("exit %d, stdout of %d bytes, %d requests, stderr\n%s", code, len(stdout), s.requests.Load(), stderr)
			}
		})
	}
}

// A path that cannot be written must not cost a token that is made only once.
func TestTokenOutputRefusedBeforeRequest(t *testing.T) {
	for _, command := range []string{"auth login", "operator create", "account create", "token create --operator", "token create --agent agt_fresh"} {
		for _, path := range []string{"folder", "protected", "file-as-parent", "no-parent"} {
			t.Run(strings.ReplaceAll(command, " ", "-")+"/"+path, func(t *testing.T) {
				s := newTokenOutputServer(t)
				out := filepath.Join(t.TempDir(), "out")
				switch path {
				case "folder":
					liMust(t, os.Mkdir(out, 0o700))
				case "protected":
					if os.Geteuid() == 0 {
						t.Skip("root writes into a protected file")
					}
					liMust(t, os.WriteFile(out, []byte(savedTestToken+"\n"), 0o400))
				case "file-as-parent":
					out = filepath.Join(s.input, "out")
				case "no-parent":
					out = filepath.Join(out, "out")
					if strings.HasPrefix(command, "token create") { // It makes the folder itself.
						if stdout, _, code := s.run(t, command, out); code != 0 || stdout != "" {
							t.Errorf("exit %d and stdout of %d bytes", code, len(stdout))
						}
						checkOutputToken(t, out, accountCreateTestOperatorToken)
						return
					}
				}
				unchanged := assertHomeUnchanged(t, s.home)
				stdout, stderr, code := s.run(t, command, out)
				cause, found := strings.CutPrefix(stderr, "witself: --out cannot be written, so nothing was created in this run: ")
				if code != 1 || stdout != "" || s.requests.Load() != 0 || !found || cause == "\n" || strings.Count(cause, "\n") != 1 {
					t.Errorf("exit %d, stdout of %d bytes, %d requests, stderr\n%s", code, len(stdout), s.requests.Load(), stderr)
				}
				unchanged()
				if path == "protected" {
					checkOutputToken(t, out, savedTestToken)
				}
			})
		}
	}
}

// A file that is made and removed again could be the one that another command
// has just written. The time of the folder shows it.
func TestTokenOutputAfterRefusedRequest(t *testing.T) {
	for _, command := range []string{"auth login", "operator create", "account create", "token create --operator", "token create --agent agt_fresh"} {
		t.Run(strings.ReplaceAll(command, " ", "-"), func(t *testing.T) {
			s := newTokenOutputServer(t)
			s.refusing = true
			dir := t.TempDir()
			old, absent := filepath.Join(dir, "old"), filepath.Join(dir, "new")
			liMust(t, os.WriteFile(old, []byte(savedTestToken+"\n"), 0o600))
			past := time.Now().Add(-time.Hour).Truncate(time.Second)
			liMust(t, os.Chtimes(dir, past, past))
			for _, out := range []string{old, absent} {
				requests := s.requests.Load()
				if stdout, _, code := s.run(t, command, out); code != 1 || stdout != "" || s.requests.Load() == requests {
					t.Errorf("exit %d and stdout of %d bytes", code, len(stdout))
				}
			}
			if info, err := os.Stat(dir); err != nil || !info.ModTime().Equal(past) {
				t.Error("made a file in the folder")
			}
			checkOutputToken(t, old, savedTestToken)
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Error("left a new file")
			}
		})
	}
}

// The folder disappears while the server answers, after the check of the path.
func TestTokenOutputWriteFailure(t *testing.T) {
	for _, tc := range []struct{ name, command, before string }{
		{"login", "auth login", "logged in as operator " + accountCreateTestOperatorID + "\n"},
		{"operator", "operator create", "created operator " + accountCreateTestOperatorID + " (spare), token tok_created\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTokenOutputServer(t)
			dir := t.TempDir()
			s.answering = func() {
				if os.Remove(dir) != nil {
					t.Error("could not remove the folder")
				}
			}
			out := filepath.Join(dir, "out")
			stdout, stderr, code := s.run(t, tc.command, out)
			if code != 1 || stdout != accountCreateTestOperatorToken+"\n" {
				t.Errorf("exit %d and stdout of %d bytes, want exit 1 and the token once", code, len(stdout))
			}
			cause, found := strings.CutPrefix(stderr, tc.before+"witself: writing "+out+": ")
			cause, last := strings.CutSuffix(cause, " — printing the token once instead:\n")
			if !found || !last || cause == "" || strings.Contains(cause, "\n") {
				t.Errorf("unexpected messages:\n%s", stderr)
			}
		})
	}
}

// The file holds the token by then, so printing it would make a second copy.
func TestTokenOutputNotFlushed(t *testing.T) {
	failure := fmt.Errorf("%w: %w", local.ErrTokenNotFlushed, errors.New("synthetic failure"))
	for _, command := range []string{"auth login", "operator create", "account create", "token create --operator", "token create --agent agt_fresh"} {
		t.Run(strings.ReplaceAll(command, " ", "-"), func(t *testing.T) {
			s := newTokenOutputServer(t)
			t.Cleanup(func() { writeTokenOutput = local.WriteTokenFile })
			writeTokenOutput = func(path, token string) error {
				liMust(t, local.WriteTokenFile(path, token))
				return failure
			}
			out := filepath.Join(t.TempDir(), "out")
			stdout, stderr, code := s.run(t, command, out)
			want := "witself: writing " + out + ": the file holds the token, but the disk has not confirmed it: synthetic failure\n"
			if command == "account create" {
				saved, err := local.TokenPath("default")
				liMust(t, err)
				want += "    the account is saved as \"default\" and its token is in " + saved + "\n"
			}
			if code != 1 || stdout != "" || !strings.HasSuffix(stderr, want) || strings.Contains(stderr, accountCreateTestOperatorToken) {
				t.Errorf("exit %d, stdout of %d bytes, stderr\n%s\nwant at the end\n%s", code, len(stdout), stderr, want)
			}
			checkOutputToken(t, out, accountCreateTestOperatorToken)
		})
	}
	// Here the file is the owner token of the account, behind a link.
	t.Run("account-recover", func(t *testing.T) {
		stdout, stderr, code := capturePlanCLI(t, func() int {
			return printUnsavedRecovery(failure, accountCreateTestAccountID, defaultControlPlane, accountCreateTestOperatorToken)
		})
		if code != 1 || stdout != "" || stderr != "witself: saving recovered token: the file holds the token, but the disk has not confirmed it: synthetic failure\n" {
			t.Errorf("exit %d, stdout of %d bytes, stderr\n%s", code, len(stdout), stderr)
		}
	})
}

// saveOutputAccount saves an account that none of the commands names.
func saveOutputAccount(t *testing.T) string {
	t.Helper()
	liMust(t, local.Save("other", local.Account{ID: "acc_other"}, savedTestToken))
	path, err := local.TokenPath("other")
	liMust(t, err)
	return path
}

func checkSavedOutputRefused(t *testing.T, s *tokenOutputServer, command, owner, out string) {
	t.Helper()
	unchanged := assertHomeUnchanged(t, s.home)
	stdout, stderr, code := s.run(t, command, out)
	want := fmt.Sprintf("witself: --out belongs to --account %s. Rerun witself %s with --out FILE outside saved accounts\n", owner, command)
	if code != 1 || stdout != "" || stderr != want || s.requests.Load() != 0 {
		t.Errorf("exit %d, %d requests, stderr\n%s\nwant\n%s", code, s.requests.Load(), stderr, want)
	}
	unchanged()
}

func TestTokenOutputRefusesSavedAccount(t *testing.T) {
	for _, command := range []string{"auth login", "account create", "operator create"} {
		t.Run(strings.ReplaceAll(command, " ", "-"), func(t *testing.T) {
			s := newTokenOutputServer(t)
			checkSavedOutputRefused(t, s, command, "other", saveOutputAccount(t))
		})
	}
	t.Run("account-create-own", func(t *testing.T) {
		s := newTokenOutputServer(t)
		out, err := local.TokenPath("default")
		liMust(t, err)
		checkSavedOutputRefused(t, s, "account create", "default", out)
	})
}
