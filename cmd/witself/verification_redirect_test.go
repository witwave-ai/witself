package main

import (
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func TestVerificationResendRedirectAdvice(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "WITSELF_HOME", "CLAUDE_CONFIG_DIR", "DSH_HOME"} {
		t.Setenv(key, filepath.Join(home, key))
	}
	credential := rand.Text()
	if err := local.Save(connectionRouteAccount, local.Account{ID: connectionRouteID}, credential); err != nil {
		t.Fatal(err)
	}
	if err := transcriptcapture.SaveConfig(transcriptcapture.Config{
		Runtime: transcriptcapture.RuntimeClaudeCode, CaptureMode: transcriptcapture.ModeMessages, HookMode: transcriptcapture.HookModeUser,
		Account: connectionRouteAccount, AccountID: connectionRouteID,
		Agent: "worker", AgentID: "agt_worker", AgentName: "worker", Location: transcriptcapture.Location{ID: "loc_home"},
	}); err != nil {
		t.Fatal(err)
	}

	var foreign atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		foreign.Add(1)
	}))
	defer target.Close()
	const suffix = "/private-path?private-query#private-fragment"
	absolute := strings.Replace(target.URL, "://", "://private-user@", 1) + suffix
	for _, tc := range []struct {
		status   int
		location string
		want     string
	}{
		{301, absolute, target.URL},
		{302, suffix, ""},
		{303, "", "without a usable address"},
		{307, absolute, target.URL},
		{308, target.URL + "/%zz" + suffix, "without a usable address"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var requests atomic.Int32
			var repaired atomic.Bool
			issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/accounts/"+connectionRouteID+":resend-verification" || r.Header.Get("Authorization") != "Bearer "+credential {
					t.Error("unexpected verification resend request")
				}
				if !repaired.Load() {
					w.Header().Set("Location", tc.location)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, `{"error":"private-body"}`)
					return
				}
				_, _ = io.WriteString(w, `{"verification_email_sent":true,"email":"test@example.invalid"}`)
			}))
			defer issuer.Close()
			resend := func() int {
				return accountCmd([]string{"resend-verification", "--account", connectionRouteAccount, "--endpoint", issuer.URL})
			}
			unchanged := assertHomeUnchanged(t, home)
			stdout, stderr, code := capturePlanCLI(t, resend)
			unchanged()
			if code != 1 || stdout != "" || requests.Load() != 1 || foreign.Load() != 0 {
				t.Fatalf("resend exit %d, issuer/target requests %d/%d", code, requests.Load(), foreign.Load())
			}
			want := tc.want
			if tc.location == suffix {
				want = issuer.URL
			}
			if !strings.Contains(stderr, fmt.Sprintf("redirect (%d)", tc.status)) || !strings.Contains(stderr, want) ||
				!strings.Contains(stderr, "independently and run again with --endpoint") {
				t.Error("missing verification redirect guidance")
			}
			if strings.Contains(stderr, "private-") || strings.Contains(stderr, credential) {
				t.Error("verification error included private data")
			}

			// Check the issuer independently, then retry there once it is fixed.
			repaired.Store(true)
			_, stderr, code = capturePlanCLI(t, resend)
			if code != 0 || !strings.Contains(stderr, "verification email re-sent") || requests.Load() != 2 || foreign.Load() != 0 {
				t.Errorf("retry exit %d, issuer/target requests %d/%d", code, requests.Load(), foreign.Load())
			}
		})
	}
}
