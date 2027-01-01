package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	_ "unsafe" // for go:linkname

	"github.com/witwave-ai/witself/internal/local"
)

const savedTestToken = "synthetic-saved-token-of-another-account"

// The flush of a folder, which no file system here fails by itself.
//
//go:linkname syncTokenFolder github.com/witwave-ai/witself/internal/local.syncTokenFolder
var syncTokenFolder func(string) error

// tokenOutputServer issues the same made-up credential to every command that
// receives one only once.
type tokenOutputServer struct {
	url, home, input string
	requests         atomic.Int32
	answering        func() // runs just before the answer with the credential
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

func outputFileInfo(t *testing.T, path string) os.FileInfo {
	t.Helper()
	// On Windows only an open file has its own identity already.
	file, err := os.Open(path)
	liMust(t, err)
	info, err := file.Stat()
	liMust(t, err)
	liMust(t, file.Close())
	return info
}

func TestTokenOutputReplacesFile(t *testing.T) {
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
			before := outputFileInfo(t, out)
			stdout, stderr, code := s.run(t, tc.command, out)
			want := strings.NewReplacer("OUT", out, "URL", s.url).Replace(tc.stderr)
			if code != 0 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout of %d bytes, stderr\n%s\nwant\n%s", code, len(stdout), stderr, want)
			}
			checkOutputToken(t, out, accountCreateTestOperatorToken)
			after := outputFileInfo(t, out)
			if os.SameFile(before, after) {
				t.Error("wrote into the file that was there before")
			}
			if runtime.GOOS != "windows" && after.Mode().Perm() != 0o600 {
				t.Errorf("mode %v", after.Mode())
			}
			if entries, err := os.ReadDir(filepath.Dir(out)); err != nil || len(entries) != 1 {
				t.Error("left another file beside the output")
			}
		})
	}
}

func TestTokenOutputWriteFailure(t *testing.T) {
	for _, tc := range []struct{ name, command, before string }{
		{"login", "auth login", ""},
		{"operator", "operator create", "created operator " + accountCreateTestOperatorID + " (spare), token tok_created\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTokenOutputServer(t)
			out := filepath.Join(t.TempDir(), "absent", "out")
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

// The file holds the token by then, so printing it would show it twice.
func TestTokenOutputFolderNotFlushed(t *testing.T) {
	s := newTokenOutputServer(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	liMust(t, err)
	original, flushed := syncTokenFolder, 0
	t.Cleanup(func() { syncTokenFolder = original })
	syncTokenFolder = func(folder string) error {
		if folder == dir {
			flushed++
		}
		return syscall.EIO
	}
	out := filepath.Join(dir, "out")
	stdout, stderr, code := s.run(t, "auth login", out)
	if code != 0 || stdout != "" || !strings.HasSuffix(stderr, "\nwrote operator token to "+out+"\n") {
		t.Errorf("exit %d, stdout of %d bytes, stderr\n%s", code, len(stdout), stderr)
	}
	if flushed != 1 {
		t.Errorf("flushed the folder %d times, want once", flushed)
	}
	checkOutputToken(t, out, accountCreateTestOperatorToken)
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

func TestTokenOutputKeepsHardLinkedAccount(t *testing.T) {
	s := newTokenOutputServer(t)
	saved := saveOutputAccount(t)
	out := filepath.Join(t.TempDir(), "second-name")
	liMust(t, os.Link(saved, out))
	if _, _, code := s.run(t, "auth login", out); code != 0 {
		t.Errorf("exit %d", code)
	}
	checkOutputToken(t, out, accountCreateTestOperatorToken)
	checkOutputToken(t, saved, savedTestToken)
}
