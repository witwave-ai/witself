package main

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func TestAuthLoginRedirectAdvice(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "WITSELF_HOME", "CLAUDE_CONFIG_DIR", "DSH_HOME"} {
		t.Setenv(key, filepath.Join(home, key))
	}
	if err := transcriptcapture.SaveConfig(transcriptcapture.Config{
		Runtime: transcriptcapture.RuntimeClaudeCode, CaptureMode: transcriptcapture.ModeMessages, HookMode: transcriptcapture.HookModeUser,
		Agent: "worker", AgentID: "agt_worker", AgentName: "worker", Location: transcriptcapture.Location{ID: "loc_home"},
	}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "bootstrap")
	credential := rand.Text()
	if err := os.WriteFile(file, []byte(credential), 0o600); err != nil {
		t.Fatal(err)
	}

	var foreign atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		foreign.Add(1)
	}))
	defer target.Close()
	const suffix = "/private-path?private-query#private-fragment"
	for _, tc := range []struct{ name, location, want string }{
		{"foreign", strings.Replace(target.URL, "://", "://private-user@", 1) + suffix, target.URL},
		{"relative", suffix, ""},
		{"malformed", target.URL + "/%zz" + suffix, "without a usable address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var initial atomic.Int32
			issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				initial.Add(1)
				w.Header().Set("Location", tc.location)
				w.WriteHeader(http.StatusTemporaryRedirect)
			}))
			defer issuer.Close()
			unchanged := assertHomeUnchanged(t, home)
			stdout, stderr, code := captureIntegrationsCLI(t, func() int {
				return run([]string{"auth", "login", "--endpoint", issuer.URL, "--bootstrap-token-file", file, "--out", filepath.Join(home, "operator")})
			})
			unchanged()
			if code != 1 || stdout != "" || initial.Load() != 1 || foreign.Load() != 0 {
				t.Fatalf("login exit %d, issuer/target requests %d/%d", code, initial.Load(), foreign.Load())
			}
			want := tc.want
			if tc.name == "relative" {
				want = issuer.URL
			}
			for _, part := range []string{"server answered with a redirect", "307", want, "independently", "run again with --endpoint"} {
				if !strings.Contains(stderr, part) {
					t.Errorf("missing redirect guidance %q", part)
				}
			}
			if strings.Contains(stderr, "private-") || strings.Contains(stderr, credential) {
				t.Error("login error included private data")
			}
		})
	}
}
