package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
)

// openSignupServer acts like the hosted control plane: an open sign-up without
// consent is refused, and one without a challenge token gets the challenge.
type openSignupServer struct {
	*httptest.Server
	mu        sync.Mutex
	manifests int
	posted    []map[string]string
}

func newOpenSignupServer(t *testing.T) *openSignupServer {
	t.Helper()
	s := &openSignupServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch r.URL.Path {
		case "/legal/versions.json":
			s.manifests++
			writeSignupLegalTestManifest(w, "terms-current", "privacy-current")
		case "/v1/accounts":
			body := map[string]string{}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			s.posted = append(s.posted, body)
			switch {
			case body["turnstile_token"] == "":
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprintf(w, `{"error":"turnstile challenge required","challenge_url":%q}`, s.URL+"/signup/challenge")
			case body["consent_terms_version"] == "":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"error":"consent_terms_version and consent_privacy_version are required for open signup"}`)
			default:
				writeAccountCreateTestResponse(w, s.URL, body["provision_id"], body["email"], 1)
			}
		case "/v1/auth/bootstrap":
			writeAccountCreateBootstrapResponse(w)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *openSignupServer) requests() (manifests int, posted []map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.manifests, slices.Clone(s.posted)
}

func (s *openSignupServer) requireSilent(t *testing.T) {
	t.Helper()
	if manifests, posted := s.requests(); manifests != 0 || len(posted) != 0 {
		t.Fatalf("the command sent requests: manifest=%d signup=%d", manifests, len(posted))
	}
}

func openSignupArgs(endpoint string, more ...string) []string {
	return append([]string{"--email", "owner@example.com", "--endpoint", endpoint}, more...)
}

// savePendingSignup leaves the journal of an unfinished sign-up for "default".
func savePendingSignup(t *testing.T, endpoint, email, invite, terms, privacy string) local.AccountProvisionJournal {
	t.Helper()
	fingerprint, err := client.AccountCreateRequestFingerprint(endpoint, "default", email, invite, "", terms, privacy)
	if err != nil {
		t.Fatal(err)
	}
	journal, _, err := local.BeginAccountProvisionJournalWithConsent("default", fingerprint, terms, privacy)
	if err != nil {
		t.Fatal(err)
	}
	return journal
}

// saveSignupAccount records that the saved sign-up has created its account.
func saveSignupAccount(t *testing.T, saved local.AccountProvisionJournal) {
	t.Helper()
	if err := local.SaveAccountProvisionCredential("default", saved.RequestFingerprint, saved.ProvisionID,
		accountCreateTestAccountID, accountCreateTestOperatorToken); err != nil {
		t.Error(err)
	}
}

func requireFinishAccountHint(t *testing.T, stderr string, code int) {
	t.Helper()
	if code != 1 || !strings.Contains(stderr, "Account "+accountCreateTestAccountID+` was already created under "default"`) ||
		!strings.Contains(stderr, "repeat the original command, with its invite if it had one") {
		t.Fatalf("exit = %d, message:\n%s\nwant how to finish the account", code, stderr)
	}
	if strings.Contains(stderr, "--name") || strings.Contains(stderr, accountCreateTestOperatorToken) {
		t.Fatalf("message offers another name or shows the token:\n%s", stderr)
	}
}

func TestOpenSignupAsksForConsentBeforeItSavesOrSends(t *testing.T) {
	for _, invite := range []string{"", "  "} {
		t.Run(fmt.Sprintf("invite %q", invite), func(t *testing.T) {
			home, server := privateAccountCreateTestHome(t), newOpenSignupServer(t)
			before := lcaTree(t, home)
			args := openSignupArgs(server.URL, "--name", "personal", "--display-name", "Owner Display", "--invite", invite,
				"--challenge", "unspent-token", "--out", "owner.token")
			stdout, stderr, code := capturePlanCLI(t, func() int { return accountCreate(args) })
			if code != 2 || stdout != "" {
				t.Fatalf("exit = %d, stdout = %q; want 2 and nothing", code, stdout)
			}
			for _, want := range []string{
				"Terms of Service: " + server.URL + "/legal/terms\n",
				"Privacy Policy: " + server.URL + "/legal/privacy\n",
				"\n    witself account create --name personal --email owner@example.com --display-name " + shellWord("Owner Display", runtime.GOOS) +
					" --challenge unspent-token --endpoint " + server.URL + " --out owner.token --accept-terms\n",
			} {
				if !strings.Contains(stderr, want) {
					t.Errorf("message lacks %q:\n%s", want, stderr)
				}
			}
			server.requireSilent(t)
			if !maps.Equal(before, lcaTree(t, home)) {
				t.Fatal("a sign-up without consent changed the home folder")
			}
		})
	}

	// The hosted service is the default, so the command does not repeat it.
	// Whatever the command does, this test must not reach that service.
	privateAccountCreateTestHome(t)
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = accountCreateRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("sent %s %s", r.Method, r.URL)
		return nil, errors.New("no network in this test")
	})
	_, stderr, code := capturePlanCLI(t, func() int { return accountCreate([]string{"--email", "you@example.com"}) })
	if code != 2 || !strings.Contains(stderr, "https://self.witwave.ai/legal/terms\n") ||
		!strings.HasSuffix(stderr, "\n    witself account create --email you@example.com --accept-terms\n") {
		t.Fatalf("default service: exit = %d, message:\n%s", code, stderr)
	}
}

// A word that belongs to no flag ends flag parsing. The flags after it would be
// ignored, and an invited sign-up could become an open one.
func TestSignupRefusesAStrayWord(t *testing.T) {
	for _, test := range []struct {
		name, word string
		args       func(endpoint string) []string
	}{
		{"display name without quotes", "Display", func(endpoint string) []string {
			return openSignupArgs(endpoint, "--display-name", "Owner", "Display", "--invite", "invite-private",
				"--challenge", "unspent-token", "--accept-terms")
		}},
		{"terms accepted before it", "Display", func(endpoint string) []string {
			return openSignupArgs(endpoint, "--accept-terms", "--display-name", "Owner", "Display", "--invite", "invite-private",
				"--challenge", "unspent-token")
		}},
		{"email after it", "personal", func(endpoint string) []string {
			return append([]string{"personal", "--invite", "invite-private", "--challenge", "unspent-token"}, openSignupArgs(endpoint)...)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			home, server := privateAccountCreateTestHome(t), newOpenSignupServer(t)
			before := lcaTree(t, home)
			stdout, stderr, code := capturePlanCLI(t, func() int { return accountCreate(test.args(server.URL)) })
			if code != 2 || stdout != "" || !strings.HasPrefix(stderr, fmt.Sprintf("witself: unexpected argument %q. ", test.word)) ||
				!strings.Contains(stderr, "that contains spaces in quotes") {
				t.Fatalf("exit = %d, stdout = %q, message:\n%s\nwant 2 and the unexpected word", code, stdout, stderr)
			}
			for _, private := range []string{"invite-private", "unspent-token"} {
				if strings.Contains(stderr, private) {
					t.Errorf("message repeats %q:\n%s", private, stderr)
				}
			}
			server.requireSilent(t)
			if !maps.Equal(before, lcaTree(t, home)) {
				t.Fatal("a refused command changed the home folder")
			}
		})
	}
}

// Older versions saved an open sign-up without consent. The server refused it,
// and the same local name could never sign up again.
func TestSavedOpenSignupWithoutConsentStartsAgain(t *testing.T) {
	home, server := privateAccountCreateTestHome(t), newOpenSignupServer(t)
	old := savePendingSignup(t, server.URL, "owner@example.com", "", "", "")
	before := lcaTree(t, home)
	_, stderr, code := capturePlanCLI(t, func() int { return accountCreate(openSignupArgs(server.URL)) })
	if code != 2 || !strings.Contains(stderr, "The sign-up saved for this name has no acceptance") ||
		!strings.Contains(stderr, "witself account create --email owner@example.com --endpoint "+server.URL+" --accept-terms\n") {
		t.Fatalf("exit = %d, message:\n%s", code, stderr)
	}
	server.requireSilent(t)
	if !maps.Equal(before, lcaTree(t, home)) {
		t.Fatal("a retry without consent changed the saved sign-up")
	}

	stdout, stderr, code := capturePlanCLI(t, func() int { return accountCreate(openSignupArgs(server.URL, "--accept-terms")) })
	if code != 1 || !strings.Contains(stderr, "turnstile challenge required") ||
		!strings.Contains(stdout, "recording consent to Terms of Service vterms-current and Privacy Policy vprivacy-current") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q; want the challenge", code, stdout, stderr)
	}
	fresh, err := local.ReadAccountProvisionJournal("default")
	if err != nil || fresh.ProvisionID == old.ProvisionID || fresh.RequestFingerprint == old.RequestFingerprint ||
		fresh.AcceptedTermsVersion != "terms-current" || fresh.AcceptedPrivacyVersion != "privacy-current" {
		t.Fatalf("saved sign-up = %+v, %v; want a new request with the current versions", fresh, err)
	}

	// From here it is an ordinary sign-up: the consent is saved with it.
	if code := accountCreate(openSignupArgs(server.URL, "--challenge", "token")); code != 0 {
		t.Fatalf("exit after the challenge = %d, want 0", code)
	}
	assertAccountCreateSaved(t, home)
	manifests, posted := server.requests()
	if manifests != 1 || len(posted) != 2 {
		t.Fatalf("requests: manifest=%d signup=%d; want 1 and 2", manifests, len(posted))
	}
	for _, body := range posted {
		if body["provision_id"] != fresh.ProvisionID ||
			body["consent_terms_version"] != "terms-current" || body["consent_privacy_version"] != "privacy-current" {
			t.Fatalf("sent %v; want the new request", body)
		}
	}
}

func TestSavedSignupWithAnotherStateIsNeverStartedAgain(t *testing.T) {
	for _, flags := range [][]string{nil, {"--accept-terms"}} {
		t.Run(fmt.Sprintf("flags %v", flags), func(t *testing.T) {
			t.Run("consent is saved", func(t *testing.T) {
				home, server := privateAccountCreateTestHome(t), newOpenSignupServer(t)
				saved := savePendingSignup(t, server.URL, "owner@example.com", "", "terms-old", "privacy-old")
				before := lcaTree(t, home)
				if code := accountCreate(openSignupArgs(server.URL, flags...)); code != 1 {
					t.Fatalf("exit = %d, want 1 for the challenge", code)
				}
				manifests, posted := server.requests()
				if manifests != 0 || len(posted) != 1 || posted[0]["provision_id"] != saved.ProvisionID ||
					posted[0]["consent_terms_version"] != "terms-old" || posted[0]["consent_privacy_version"] != "privacy-old" {
					t.Fatalf("manifest=%d, sent %v; want the saved request", manifests, posted)
				}
				if !maps.Equal(before, lcaTree(t, home)) {
					t.Fatal("the saved consent changed")
				}
			})
			t.Run("account is saved", func(t *testing.T) {
				home, server := privateAccountCreateTestHome(t), newOpenSignupServer(t)
				saved := savePendingSignup(t, server.URL, "owner@example.com", "", "", "")
				saveSignupAccount(t, saved)
				if code := accountCreate(openSignupArgs(server.URL, flags...)); code != 0 {
					t.Fatalf("exit = %d, want 0", code)
				}
				server.requireSilent(t)
				assertAccountCreateSaved(t, home)
			})
			// An invite sign-up needs no consent, so the server may have
			// created its account even though the journal does not say so.
			for _, other := range []struct{ name, email, invite string }{
				{"other request with an invite", "owner@example.com", "invite-private"},
				{"other request with another email", "other@example.com", ""},
			} {
				t.Run(other.name, func(t *testing.T) {
					home, server := privateAccountCreateTestHome(t), newOpenSignupServer(t)
					savePendingSignup(t, server.URL, other.email, other.invite, "", "")
					before := lcaTree(t, home)
					_, stderr, code := capturePlanCLI(t, func() int { return accountCreate(openSignupArgs(server.URL, flags...)) })
					if code != 1 || !strings.Contains(stderr, `A different sign-up is saved under "default", and an account may already exist for it. `) ||
						!strings.Contains(stderr, "--name") {
						t.Fatalf("exit = %d, message:\n%s", code, stderr)
					}
					server.requireSilent(t)
					if !maps.Equal(before, lcaTree(t, home)) {
						t.Fatal("another saved sign-up changed")
					}
				})
			}
			t.Run("other request has an account", func(t *testing.T) {
				home, server := privateAccountCreateTestHome(t), newOpenSignupServer(t)
				saveSignupAccount(t, savePendingSignup(t, server.URL, "owner@example.com", "invite-private", "", ""))
				before := lcaTree(t, home)
				_, stderr, code := capturePlanCLI(t, func() int { return accountCreate(openSignupArgs(server.URL, flags...)) })
				requireFinishAccountHint(t, stderr, code)
				if !maps.Equal(before, lcaTree(t, home)) {
					t.Fatal("the saved account changed")
				}
				// The advice is right: the original command finishes it.
				if code := accountCreate(openSignupArgs(server.URL, "--invite", "invite-private")); code != 0 {
					t.Fatalf("exit of the original command = %d, want 0", code)
				}
				server.requireSilent(t)
				assertAccountCreateSaved(t, home)
			})
			t.Run("name has an account", func(t *testing.T) {
				home, server := privateAccountCreateTestHome(t), newOpenSignupServer(t)
				savePendingSignup(t, server.URL, "owner@example.com", "", "", "")
				if err := local.Save("default", local.Account{ID: accountCreateTestAccountID}, accountCreateTestOperatorToken); err != nil {
					t.Fatal(err)
				}
				before := lcaTree(t, home)
				if code := accountCreate(openSignupArgs(server.URL, flags...)); code != 1 {
					t.Fatalf("exit = %d, want 1 for the taken name", code)
				}
				server.requireSilent(t)
				if !maps.Equal(before, lcaTree(t, home)) {
					t.Fatal("a taken name lost its saved sign-up")
				}
			})
		})
	}
}

// Another run can save a sign-up, and its account, while this one reads the
// legal versions.
func TestSignupConflictReadsTheSavedSignupAgain(t *testing.T) {
	privateAccountCreateTestHome(t)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/legal/versions.json" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		saveSignupAccount(t, savePendingSignup(t, server.URL, "owner@example.com", "invite-private", "", ""))
		writeSignupLegalTestManifest(w, "terms-current", "privacy-current")
	}))
	defer server.Close()
	_, stderr, code := capturePlanCLI(t, func() int { return accountCreate(openSignupArgs(server.URL, "--accept-terms")) })
	requireFinishAccountHint(t, stderr, code)
}

func TestShellWordKeepsOneArgument(t *testing.T) {
	for _, test := range []struct{ goos, value, want string }{
		{"darwin", "you+test@example.com", "you+test@example.com"},
		{"darwin", "=ls", "'=ls'"},
		{"linux", "Owner's $HOME", `'Owner'\''s $HOME'`},
		{"linux", `C:\token`, `'C:\token'`},
		{"windows", `C:\Users\me\owner.token`, `C:\Users\me\owner.token`},
		// cmd.exe and PowerShell read these the same way.
		{"windows", "Owner's Display & Co, Ltd", `"Owner's Display & Co, Ltd"`},
		{"windows", "Owner\u2019s Display", "\"Owner\u2019s Display\""},
		{"windows", `C:\My Files\owner.token`, `"C:\My Files\owner.token"`},
		{"windows", "@acme", `"@acme"`},
		// No form suits both, so these are for PowerShell.
		{"windows", "Owner's $HOME", "'Owner''s $HOME'"},
		{"windows", "Owner\u2019s $HOME", "'Owner\u2019\u2019s $HOME'"},
		{"windows", `the "Owner"`, `'the "Owner"'`},
		{"windows", "the \u201cOwner\u201d", "'the \u201cOwner\u201d'"},
		{"windows", "a`b", "'a`b'"},
		{"windows", "%PATH%", "'%PATH%'"},
		{"windows", "Owner!", "'Owner!'"},
		{"windows", "a^b", "'a^b'"},
		{"windows", `C:\My Files\`, `'C:\My Files\'`},
	} {
		if got := shellWord(test.value, test.goos); got != test.want {
			t.Errorf("shellWord(%q, %s) = %s, want %s", test.value, test.goos, got, test.want)
		}
	}
}
