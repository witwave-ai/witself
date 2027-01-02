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
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
)

const (
	accountCreateTestAccountID     = "acc_abcdefghijklmnop"
	accountCreateTestOperatorID    = "opr_abcdefghijklmnop"
	accountCreateTestOperatorToken = "witself_opr_accountCreateRecovery"
)

type accountCreateRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn accountCreateRoundTripFunc) RoundTrip(
	request *http.Request,
) (*http.Response, error) {
	return fn(request)
}

func TestAccountCreateResumesAmbiguousProvisionWithSameID(t *testing.T) {
	home := privateAccountCreateTestHome(t)
	var mu sync.Mutex
	var provisionIDs []string
	var createCalls int
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		switch request.URL.Path {
		case "/v1/accounts":
			var body struct {
				ProvisionID string `json:"provision_id"`
				Email       string `json:"email"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			createCalls++
			call := createCalls
			provisionIDs = append(provisionIDs, body.ProvisionID)
			mu.Unlock()
			if call <= 3 {
				writer.WriteHeader(http.StatusBadGateway)
				_, _ = writer.Write([]byte(`{"error":"ambiguous result"}`))
				return
			}
			writeAccountCreateTestResponse(
				writer, server.URL, body.ProvisionID, body.Email, call,
			)
		case "/v1/auth/bootstrap":
			writeAccountCreateBootstrapResponse(writer)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	args := accountCreateTestArgs(server.URL, "invite-private")
	if code := accountCreate(args); code != 1 {
		t.Fatalf("first account create exit = %d, want 1", code)
	}
	path, err := local.AccountProvisionJournalPath("default")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		"owner@example.com", "invite-private", "Owner Display", server.URL,
	} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("pending journal contains %q", forbidden)
		}
	}
	assertAccountCreatePrivateTestFile(t, path)

	if code := accountCreate(args); code != 0 {
		t.Fatalf("resumed account create exit = %d, want 0", code)
	}
	if len(provisionIDs) != 4 || provisionIDs[0] == "" {
		t.Fatalf("provision ids = %#v", provisionIDs)
	}
	for _, provisionID := range provisionIDs[1:] {
		if provisionID != provisionIDs[0] {
			t.Fatalf("provision ids changed across restart: %#v", provisionIDs)
		}
	}
	assertAccountCreateSaved(t, home)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal survived successful save: %v", err)
	}
}

func TestAccountCreateAllowsOmittedInvite(t *testing.T) {
	home := privateAccountCreateTestHome(t)
	const (
		termsVersion   = "terms-2026.08"
		privacyVersion = "privacy-2026.08"
	)
	var gotInvite *string
	var gotChallenge, gotTerms, gotPrivacy string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		switch request.URL.Path {
		case "/legal/versions.json":
			writeSignupLegalTestManifest(writer, termsVersion, privacyVersion)
		case "/v1/accounts":
			var body struct {
				ProvisionID    string  `json:"provision_id"`
				Email          string  `json:"email"`
				Invite         *string `json:"invite"`
				TurnstileToken string  `json:"turnstile_token"`
				ConsentTerms   string  `json:"consent_terms_version"`
				ConsentPrivacy string  `json:"consent_privacy_version"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			gotInvite = body.Invite
			gotChallenge = body.TurnstileToken
			gotTerms = body.ConsentTerms
			gotPrivacy = body.ConsentPrivacy
			writeAccountCreateTestResponse(
				writer, server.URL, body.ProvisionID, body.Email, 1,
			)
		case "/v1/auth/bootstrap":
			writeAccountCreateBootstrapResponse(writer)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	args := []string{
		"--email", "owner@example.com",
		"--display-name", "Owner Display",
		"--accept-terms",
		"--challenge", "challenge-response",
		"--endpoint", server.URL,
	}
	if code := accountCreate(args); code != 0 {
		t.Fatalf("invite-less account create exit = %d, want 0", code)
	}
	if gotInvite == nil || *gotInvite != "" ||
		gotChallenge != "challenge-response" ||
		gotTerms != termsVersion || gotPrivacy != privacyVersion {
		t.Fatalf(
			"open signup request invite=%v challenge=%q consent=%q/%q",
			gotInvite, gotChallenge, gotTerms, gotPrivacy,
		)
	}
	assertAccountCreateSaved(t, home)
}

func TestAccountCreateResumesConsentAfterLegalVersionBump(t *testing.T) {
	const (
		acceptedTermsVersion   = "terms-2026.08"
		acceptedPrivacyVersion = "privacy-2026.08"
		bumpedTermsVersion     = "terms-2026.09"
		bumpedPrivacyVersion   = "privacy-2026.09"
	)
	home := privateAccountCreateTestHome(t)
	type provisionRequest struct {
		ProvisionID           string `json:"provision_id"`
		Email                 string `json:"email"`
		ConsentTermsVersion   string `json:"consent_terms_version"`
		ConsentPrivacyVersion string `json:"consent_privacy_version"`
	}
	var mu sync.Mutex
	var requests []provisionRequest
	var manifestCalls int
	const (
		controlPlaneEndpoint = "https://control.example"
		cellEndpoint         = "https://cell.example"
	)
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	http.DefaultTransport = accountCreateRoundTripFunc(func(
		request *http.Request,
	) (*http.Response, error) {
		response := func(status int, body string) (*http.Response, error) {
			return &http.Response{
				StatusCode: status,
				Status:     http.StatusText(status),
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    request,
			}, nil
		}
		switch request.URL.Path {
		case "/legal/versions.json":
			mu.Lock()
			manifestCalls++
			call := manifestCalls
			mu.Unlock()
			if call > 1 {
				return response(http.StatusServiceUnavailable, `{}`)
			}
			return response(http.StatusOK, signupLegalTestManifest(acceptedTermsVersion, acceptedPrivacyVersion))
		case "/v1/accounts":
			var body provisionRequest
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
				return response(http.StatusBadRequest, `{}`)
			}
			mu.Lock()
			requests = append(requests, body)
			call := len(requests)
			mu.Unlock()
			if call <= 3 {
				return response(
					http.StatusBadGateway, `{"error":"ambiguous result"}`,
				)
			}
			encoded, err := json.Marshal(map[string]any{
				"schema_version":  "witself.v0",
				"provision_id":    body.ProvisionID,
				"replayed":        true,
				"account_id":      accountCreateTestAccountID,
				"operator_id":     accountCreateTestOperatorID,
				"email":           body.Email,
				"status":          "pending",
				"bootstrap_token": "witself_boot_accountCreateRecovery",
				"cell": map[string]string{
					"name":     "civo-dev-usw1-1",
					"endpoint": cellEndpoint,
				},
			})
			if err != nil {
				t.Error(err)
				return response(http.StatusInternalServerError, `{}`)
			}
			return response(http.StatusCreated, string(encoded))
		case "/v1/auth/bootstrap":
			return response(
				http.StatusOK,
				`{"operator_id":"`+accountCreateTestOperatorID+`",`+
					`"operator_token":"`+accountCreateTestOperatorToken+`"}`,
			)
		default:
			return response(http.StatusNotFound, `{}`)
		}
	})

	initialArgs := append(
		accountCreateTestArgs(controlPlaneEndpoint, "invite-private"),
		"--accept-terms",
	)
	if code := accountCreate(initialArgs); code != 1 {
		t.Fatalf("initial consentful account create exit = %d, want 1", code)
	}
	journal, err := local.ReadAccountProvisionJournal("default")
	if err != nil {
		t.Fatal(err)
	}
	if journal.AcceptedTermsVersion != acceptedTermsVersion ||
		journal.AcceptedPrivacyVersion != acceptedPrivacyVersion {
		t.Fatalf("accepted versions in journal = %+v", journal)
	}
	originalFingerprint, err := client.AccountCreateRequestFingerprint(
		controlPlaneEndpoint, "default", "owner@example.com", "invite-private",
		"Owner Display", acceptedTermsVersion, acceptedPrivacyVersion,
	)
	if err != nil {
		t.Fatal(err)
	}
	bumpedFingerprint, err := client.AccountCreateRequestFingerprint(
		controlPlaneEndpoint, "default", "owner@example.com", "invite-private",
		"Owner Display", bumpedTermsVersion, bumpedPrivacyVersion,
	)
	if err != nil {
		t.Fatal(err)
	}
	if journal.RequestFingerprint != originalFingerprint ||
		bumpedFingerprint == originalFingerprint {
		t.Fatalf(
			"journal fingerprint = %q, original = %q, bumped = %q",
			journal.RequestFingerprint, originalFingerprint, bumpedFingerprint,
		)
	}

	// Acceptance is already durable in the journal, so the retry does not need
	// to repeat --accept-terms. An unavailable manifest after a legal-version
	// change must not prevent reproducing the original consentful request.
	resumeArgs := accountCreateTestArgs(controlPlaneEndpoint, "invite-private")
	if code := accountCreate(resumeArgs); code != 0 {
		t.Fatalf("resumed consentful account create exit = %d, want 0", code)
	}
	mu.Lock()
	gotRequests := append([]provisionRequest(nil), requests...)
	gotManifestCalls := manifestCalls
	mu.Unlock()
	if gotManifestCalls != 1 {
		t.Fatalf("manifest calls = %d; recovery must not fetch again", gotManifestCalls)
	}
	if len(gotRequests) != 4 || gotRequests[0].ProvisionID == "" {
		t.Fatalf("provision requests = %#v", gotRequests)
	}
	for _, request := range gotRequests {
		if request.ProvisionID != gotRequests[0].ProvisionID ||
			request.ConsentTermsVersion != acceptedTermsVersion ||
			request.ConsentPrivacyVersion != acceptedPrivacyVersion {
			t.Fatalf("provision request changed across legal bump: %#v", gotRequests)
		}
	}
	assertAccountCreateSaved(t, home)
}

func TestAccountCreateChallengeResumesSameProvision(t *testing.T) {
	home := privateAccountCreateTestHome(t)
	var mu sync.Mutex
	var provisionIDs []string
	var tokens []*string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		switch request.URL.Path {
		case "/v1/accounts":
			var body struct {
				ProvisionID    string  `json:"provision_id"`
				Email          string  `json:"email"`
				TurnstileToken *string `json:"turnstile_token"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			provisionIDs = append(provisionIDs, body.ProvisionID)
			tokens = append(tokens, body.TurnstileToken)
			call := len(provisionIDs)
			mu.Unlock()
			if body.TurnstileToken == nil {
				writer.WriteHeader(http.StatusForbidden)
				_, _ = writer.Write([]byte(
					`{"schema_version":"witself.v0",` +
						`"error":"turnstile challenge required",` +
						`"challenge_url":"` + server.URL + `/signup/challenge"}`,
				))
				return
			}
			writeAccountCreateTestResponse(
				writer, server.URL, body.ProvisionID, body.Email, call,
			)
		case "/v1/auth/bootstrap":
			writeAccountCreateBootstrapResponse(writer)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	args := accountCreateTestArgs(server.URL, "invite-private")
	stdout, stderr, code := captureFactDeleteCLI(t, func() int {
		return accountCreate(args)
	})
	if code != 1 || stdout != "" ||
		!strings.Contains(stderr, "witself: turnstile challenge required") ||
		!strings.Contains(
			stderr,
			"open "+server.URL+"/signup/challenge, complete the check, re-run with --challenge <token>",
		) {
		t.Fatalf("challenge run = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	journalPath, err := local.AccountProvisionJournalPath("default")
	if err != nil {
		t.Fatal(err)
	}
	journal, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(journal), "challenge") {
		t.Fatalf("pending journal contains challenge material: %s", journal)
	}

	args = append(args, "--challenge", "challenge-response")
	stdout, stderr, code = captureFactDeleteCLI(t, func() int {
		return accountCreate(args)
	})
	if code != 0 {
		t.Fatalf("challenge retry = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	mu.Lock()
	gotProvisionIDs := append([]string(nil), provisionIDs...)
	gotTokens := append([]*string(nil), tokens...)
	mu.Unlock()
	if len(gotProvisionIDs) != 2 || gotProvisionIDs[0] == "" ||
		gotProvisionIDs[1] != gotProvisionIDs[0] {
		t.Fatalf("provision ids = %#v", gotProvisionIDs)
	}
	if len(gotTokens) != 2 || gotTokens[0] != nil || gotTokens[1] == nil ||
		*gotTokens[1] != "challenge-response" {
		t.Fatalf("turnstile tokens = %#v", gotTokens)
	}
	assertAccountCreateSaved(t, home)
}

func TestAccountCreateResumesAfterProvisionBeforeLogin(t *testing.T) {
	home := privateAccountCreateTestHome(t)
	var mu sync.Mutex
	var provisionIDs []string
	var bootstrapCalls int
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		switch request.URL.Path {
		case "/v1/accounts":
			var body struct {
				ProvisionID string `json:"provision_id"`
				Email       string `json:"email"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			provisionIDs = append(provisionIDs, body.ProvisionID)
			call := len(provisionIDs)
			mu.Unlock()
			writeAccountCreateTestResponse(
				writer, server.URL, body.ProvisionID, body.Email, call,
			)
		case "/v1/auth/bootstrap":
			mu.Lock()
			bootstrapCalls++
			call := bootstrapCalls
			mu.Unlock()
			if call == 1 {
				writer.WriteHeader(http.StatusInternalServerError)
				return
			}
			writeAccountCreateBootstrapResponse(writer)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	args := accountCreateTestArgs(server.URL, "invite-private")
	if code := accountCreate(args); code != 1 {
		t.Fatalf("pre-login account create exit = %d, want 1", code)
	}
	record, err := local.ReadAccountProvisionJournal("default")
	if err != nil {
		t.Fatal(err)
	}
	if record.AccountID != "" || record.OperatorToken != "" {
		t.Fatalf("pre-login journal retained credential: %+v", record)
	}
	if code := accountCreate(args); code != 0 {
		t.Fatalf("resumed pre-login account create exit = %d, want 0", code)
	}
	if len(provisionIDs) != 2 || provisionIDs[0] != provisionIDs[1] {
		t.Fatalf("provision ids = %#v", provisionIDs)
	}
	assertAccountCreateSaved(t, home)
}

func TestAccountCreateResumesCredentialBeforeLocalSave(t *testing.T) {
	home := privateAccountCreateTestHome(t)
	var mu sync.Mutex
	var createCalls, bootstrapCalls int
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		switch request.URL.Path {
		case "/v1/accounts":
			var body struct {
				ProvisionID string `json:"provision_id"`
				Email       string `json:"email"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			createCalls++
			call := createCalls
			mu.Unlock()
			writeAccountCreateTestResponse(
				writer, server.URL, body.ProvisionID, body.Email, call,
			)
		case "/v1/auth/bootstrap":
			mu.Lock()
			bootstrapCalls++
			mu.Unlock()
			// Block the durable local token directory only after the remote
			// bootstrap succeeds. The private journal credential write uses a
			// disjoint path and must survive this local-save failure.
			if err := writeAccountCreatePrivateTestFile(
				filepath.Join(home, "tokens"), []byte("blocked"),
			); err != nil {
				t.Error(err)
			}
			writeAccountCreateBootstrapResponse(writer)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	args := accountCreateTestArgs(server.URL, "invite-private")
	if code := accountCreate(args); code != 1 {
		t.Fatalf("pre-save account create exit = %d, want 1", code)
	}
	record, err := local.ReadAccountProvisionJournal("default")
	if err != nil {
		t.Fatal(err)
	}
	if record.AccountID != accountCreateTestAccountID ||
		record.OperatorToken != accountCreateTestOperatorToken {
		t.Fatalf("credential handoff journal = %+v", record)
	}
	if err := os.Remove(filepath.Join(home, "tokens")); err != nil {
		t.Fatal(err)
	}
	if code := accountCreate(args); code != 0 {
		t.Fatalf("resumed pre-save account create exit = %d, want 0", code)
	}
	mu.Lock()
	gotCreateCalls, gotBootstrapCalls := createCalls, bootstrapCalls
	mu.Unlock()
	if gotCreateCalls != 1 || gotBootstrapCalls != 1 {
		t.Fatalf(
			"credential resume repeated remote calls: create=%d bootstrap=%d",
			gotCreateCalls, gotBootstrapCalls,
		)
	}
	assertAccountCreateSaved(t, home)
}

// The cell has consumed the bootstrap, so no later run can get a token again.
func TestAccountCreatePrintsTokenIfJournalFails(t *testing.T) {
	s := newTokenOutputServer(t)
	path, err := local.AccountProvisionJournalPath("default")
	if err != nil {
		t.Fatal(err)
	}
	s.answering = func() {
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	}
	stdout, stderr, code := capturePlanCLI(t, func() int {
		return accountCreate(accountCreateTestArgs(s.url, "invite-private"))
	})
	if code != 1 || stdout != accountCreateTestOperatorToken+"\n" {
		t.Errorf("exit %d and stdout of %d bytes, want exit 1 and the token once", code, len(stdout))
	}
	if strings.Contains(stderr, "logged in") {
		t.Error("reported a login whose token is not saved")
	}
	if !strings.Contains(stderr, "witself: saving resumable account credential: ") ||
		!strings.HasSuffix(stderr, "\n    the server gives this token only once; put this token in a file and save it with\n"+
			"    `witself account adopt --id "+accountCreateTestAccountID+" --token-file FILE --name NEW --endpoint "+s.url+"`:\n") {
		t.Errorf("missing advice:\n%s", stderr)
	}
}

// The cell can have used the bootstrap although its answer was lost. Then it
// refuses the same command, and only a recovery gives a new token.
func TestAccountCreateLoginFailureAdvice(t *testing.T) {
	const code = "123-456-789"
	signups, recovery := 0, ""
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts":
			var body struct {
				ProvisionID string `json:"provision_id"`
				Email       string `json:"email"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error("could not decode signup")
			}
			if signups++; signups > 1 { // As internal/server answers, through the control plane.
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"provision request is no longer safely replayable"}`))
				return
			}
			writeAccountCreateTestResponse(w, server.URL, body.ProvisionID, body.Email, 1)
		case "/v1/auth/bootstrap":
			if recovery != code {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			writeAccountCreateBootstrapResponse(w)
		case "/v1/accounts/" + accountCreateTestAccountID + ":recover":
			var body struct{ Code string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error("could not decode recovery")
			}
			if recovery = body.Code; recovery == "" {
				_, _ = w.Write([]byte("{}"))
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"account_id": accountCreateTestAccountID, "email": "owner@example.com",
				"bootstrap_token": "witself_boot_accountCreateRecovery", "cell": map[string]string{"endpoint": server.URL},
			})
		default:
			t.Error("unexpected request")
		}
	}))
	t.Cleanup(server.Close)
	privateAccountCreateTestHome(t)
	args := accountCreateTestArgs(server.URL, "invite-private")
	stdout, stderr, exit := capturePlanCLI(t, func() int { return accountCreate(args) })
	command := "witself account recover --id " + accountCreateTestAccountID + " --name default --endpoint " + server.URL
	if exit != 1 || stdout != "" || !strings.HasSuffix(stderr, "witself: account created but login failed: login failed: 502 Bad Gateway\n"+
		"    the signup is saved for retry; rerun the same account create command\n"+
		"    if that answers \"conflict\" or \"no longer safely replayable\", confirm the e-mail address and use\n"+
		"    `"+command+"`\n") {
		t.Errorf("exit %d, unexpected messages:\n%s", exit, stderr)
	}
	if _, stderr, exit := capturePlanCLI(t, func() int { return accountCreate(args) }); exit != 1 || !strings.Contains(stderr, "no longer safely replayable") {
		t.Errorf("exit %d, the second answer is not the one of the advice:\n%s", exit, stderr)
	}
	recoverArgs := strings.Fields(command)[1:]
	for _, args := range [][]string{recoverArgs, append(recoverArgs, "--code", code)} {
		if stdout, stderr, exit := capturePlanCLI(t, func() int { return run(args) }); exit != 0 || stdout != "" {
			t.Errorf("exit %d, the advised command failed:\n%s", exit, stderr)
		}
	}
	if _, acct, token, err := local.Resolve("default"); err != nil || acct.ID != accountCreateTestAccountID || token != accountCreateTestOperatorToken {
		t.Error("the recovery did not save the account")
	}
}

// The code is spent by then, so the advice must work with the printed token.
func TestAccountRecoverWithoutNameAdvice(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cell := map[string]any{"cell": map[string]string{"endpoint": server.URL}}
		switch r.URL.Path {
		case "/v1/accounts/" + accountCreateTestAccountID + ":recover":
			cell["account_id"], cell["bootstrap_token"] = accountCreateTestAccountID, "witself_boot_accountCreateRecovery"
			_ = json.NewEncoder(w).Encode(cell)
		case "/v1/auth/bootstrap":
			writeAccountCreateBootstrapResponse(w)
		case "/v1/directory/" + accountCreateTestAccountID:
			_ = json.NewEncoder(w).Encode(cell)
		case "/v1/account":
			_, _ = fmt.Fprintf(w, `{"account":{"id":%q}}`, accountCreateTestAccountID)
		default:
			t.Error("unexpected request")
		}
	}))
	t.Cleanup(server.Close)
	privateAccountCreateTestHome(t)
	stdout, stderr, code := capturePlanCLI(t, func() int {
		return run([]string{"account", "recover", "--id", accountCreateTestAccountID, "--code", "123-456-789", "--endpoint", server.URL})
	})
	command := "witself account adopt --id " + accountCreateTestAccountID + " --token-file FILE --name NEW --endpoint " + server.URL
	if code != 0 || stdout != accountCreateTestOperatorToken+"\n" || stderr != "witself: saving recovered token: no local account binds this id\n"+
		"    the old owner tokens are revoked; put this new one in a file and save it with\n    `"+command+"`:\n" {
		t.Errorf("exit %d, stdout of %d bytes, stderr\n%s", code, len(stdout), stderr)
	}
	file := filepath.Join(t.TempDir(), "token")
	liMust(t, os.WriteFile(file, []byte(stdout), 0o600))
	args := strings.Fields(command)[1:]
	args[slices.Index(args, "FILE")], args[slices.Index(args, "NEW")] = file, "new"
	if _, stderr, code := capturePlanCLI(t, func() int { return run(args) }); code != 0 {
		t.Errorf("exit %d, the advised command failed:\n%s", code, stderr)
	}
}

func TestAccountCommandsNameOtherControlPlane(t *testing.T) {
	for endpoint, want := range map[string]string{
		defaultControlPlane:             "",
		defaultControlPlane + "/":       "",
		"https://other.example.com/x y": " --endpoint " + shellWord("https://other.example.com/x y", runtime.GOOS),
	} {
		_, stderr, _ := capturePlanCLI(t, func() int {
			return printAdoptableToken("saving", errors.New("synthetic failure"), "put it", accountCreateTestAccountID, endpoint, "synthetic")
		})
		if !strings.HasSuffix(stderr, " --name NEW"+want+"`:\n") {
			t.Errorf("%s: unexpected command in\n%s", endpoint, stderr)
		}
	}
}

func TestAccountCreateLocalSaveFailureAdvice(t *testing.T) {
	const advice = "    the signup is saved for retry; rerun the same account create command\n"
	unsafeStorageAdvice := "    in the folder HOME, config.json needs mode 0600, and the folders tokens, tokens/accounts and tokens/accounts/default mode 0700\n"
	if runtime.GOOS == "windows" {
		unsafeStorageAdvice = "    only you may have access to the folder HOME and to what is in it\n"
	}
	unsafeStorageAdvice += "    change that, and the same account create command finishes the signup\n"
	for _, tc := range []struct {
		name   string
		err    error
		advice string
	}{
		{"storage", errors.New("synthetic failure"), advice},
		{"unsafe", fmt.Errorf("%w synthetic failure", local.ErrAccountProvisionJournalUnsafe), unsafeStorageAdvice},
		{"settings-lock", fmt.Errorf("%w synthetic failure", local.ErrSettingsLock), ""},
		{"name-taken", fmt.Errorf("%w synthetic failure", local.ErrNameTaken), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTokenOutputServer(t)
			args := accountCreateTestArgs(s.url, "invite-private")
			for _, action := range []string{"saving local account", "resume saving local account"} {
				stdout, stderr, code := capturePlanCLI(t, func() int {
					return accountCreateWithSave(t.Context(), args, func(string, local.Account, string) error { return tc.err })
				})
				if code != 1 || stdout != "" || strings.Contains(stderr, accountCreateTestOperatorToken) {
					t.Errorf("%s: exit %d, or the token on a stream", action, code)
				}
				want := "witself: " + action + ": " + tc.err.Error() + "\n" + strings.ReplaceAll(tc.advice, "HOME", s.home)
				if !strings.HasSuffix(stderr, want) {
					t.Errorf("%s: unexpected messages:\n%s", action, stderr)
				}
			}
			requests := s.requests.Load()
			if code := accountCreate(args); code != 0 || s.requests.Load() != requests {
				t.Errorf("the next run ended with %d after %d more requests", code, s.requests.Load()-requests)
			}
			assertAccountCreateSaved(t, s.home)
		})
	}
}

// Another create can finish the same signup, or a forget and a new signup can
// take its place, before this one saves. Its record is gone in both cases.
func TestAccountCreateRecordGoneAdvice(t *testing.T) {
	for _, mode := range []string{"fresh", "resume"} {
		for _, action := range []string{"finished", "new-record"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				s := newTokenOutputServer(t)
				args := accountCreateTestArgs(s.url, "invite-private")
				if mode == "resume" {
					_, _, code := capturePlanCLI(t, func() int {
						return accountCreateWithSave(t.Context(), args, func(string, local.Account, string) error { return errors.New("synthetic failure") })
					})
					if code != 1 {
						t.Fatalf("exit %d", code)
					}
				}
				var failure error
				save := func(name string, acct local.Account, operator string) error {
					record, err := local.ReadAccountProvisionJournal(name)
					liMust(t, err)
					liMust(t, local.SaveProvisionedAccountDurable(name, acct, operator))
					liMust(t, local.DeleteAccountProvisionJournal(name, record.RequestFingerprint, record.ProvisionID, acct.ID, operator))
					if action == "new-record" {
						liMust(t, local.Delete(name))
						_, _, err := local.BeginAccountProvisionJournal(name, record.RequestFingerprint)
						liMust(t, err)
					}
					failure = local.SaveProvisionedAccountDurable(name, acct, operator)
					return failure
				}
				stdout, stderr, code := capturePlanCLI(t, func() int { return accountCreateWithSave(t.Context(), args, save) })
				if failure == nil || code != 1 || stdout != "" {
					t.Fatalf("save returned %v, exit %d, stdout of %d bytes", failure, code, len(stdout))
				}
				if !strings.HasSuffix(stderr, "saving local account: "+failure.Error()+"\n") {
					t.Errorf("advice without a record:\n%s", stderr)
				}
			})
		}
	}
}

func TestAccountCreateRejectsConflictingPendingRequest(t *testing.T) {
	privateAccountCreateTestHome(t)
	var mu sync.Mutex
	var provisionIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		if request.URL.Path != "/v1/accounts" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			ProvisionID string `json:"provision_id"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		mu.Lock()
		provisionIDs = append(provisionIDs, body.ProvisionID)
		mu.Unlock()
		writer.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()

	if code := accountCreate(accountCreateTestArgs(
		server.URL, "invite-private",
	)); code != 1 {
		t.Fatalf("first account create exit = %d, want 1", code)
	}
	if code := accountCreate(accountCreateTestArgs(
		server.URL, "different-invite",
	)); code != 1 {
		t.Fatalf("conflicting account create exit = %d, want 1", code)
	}
	mu.Lock()
	callCount := len(provisionIDs)
	mu.Unlock()
	if callCount != 3 {
		t.Fatalf("conflicting retry made remote calls: %#v", provisionIDs)
	}
}

func TestAccountCreateCleansJournalAfterCompletedLocalSave(t *testing.T) {
	home := privateAccountCreateTestHome(t)
	var remoteCalls int
	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		_ *http.Request,
	) {
		remoteCalls++
		writer.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	args := accountCreateTestArgs(server.URL, "invite-private")
	fingerprint, err := client.AccountCreateRequestFingerprint(
		server.URL, "default", "owner@example.com",
		"invite-private", "Owner Display", "", "",
	)
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := local.BeginAccountProvisionJournal("default", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.SaveAccountProvisionCredential(
		"default", fingerprint, record.ProvisionID,
		accountCreateTestAccountID, accountCreateTestOperatorToken,
	); err != nil {
		t.Fatal(err)
	}
	if err := local.SaveProvisionedAccountDurable(
		"default",
		local.Account{
			ID: accountCreateTestAccountID, Email: "owner@example.com",
		},
		accountCreateTestOperatorToken,
	); err != nil {
		t.Fatal(err)
	}

	if code := accountCreate(args); code != 0 {
		t.Fatalf("completed-journal cleanup exit = %d, want 0", code)
	}
	if remoteCalls != 0 {
		t.Fatalf("completed journal made %d remote calls", remoteCalls)
	}
	assertAccountCreateSaved(t, home)
	path, _ := local.AccountProvisionJournalPath("default")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed journal survived cleanup: %v", err)
	}
}

func accountCreateTestArgs(endpoint, invite string) []string {
	return []string{
		"--email", "owner@example.com",
		"--invite", invite,
		"--display-name", "Owner Display",
		"--endpoint", endpoint,
	}
}

func privateAccountCreateTestHome(t *testing.T) string {
	t.Helper()
	home := newAccountCreateTestHome(t)
	t.Setenv("WITSELF_HOME", home)
	t.Setenv("WITSELF_ACCOUNT", "")
	return home
}

func writeAccountCreateTestResponse(
	writer http.ResponseWriter,
	cellEndpoint, provisionID, email string,
	sequence int,
) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(writer).Encode(map[string]any{
		"schema_version":  "witself.v0",
		"provision_id":    provisionID,
		"replayed":        sequence > 1,
		"account_id":      accountCreateTestAccountID,
		"operator_id":     accountCreateTestOperatorID,
		"email":           email,
		"status":          "pending",
		"bootstrap_token": "witself_boot_accountCreateRecovery",
		"cell": map[string]string{
			"name":     "civo-dev-usw1-1",
			"endpoint": cellEndpoint,
		},
	})
}

func writeAccountCreateBootstrapResponse(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(map[string]string{
		"operator_id":    accountCreateTestOperatorID,
		"operator_token": accountCreateTestOperatorToken,
	})
}

func assertAccountCreateSaved(t *testing.T, home string) {
	t.Helper()
	name, account, operatorToken, err := local.Resolve("default")
	if err != nil {
		t.Fatal(err)
	}
	if name != "default" || account.ID != accountCreateTestAccountID ||
		account.Email != "owner@example.com" ||
		operatorToken != accountCreateTestOperatorToken {
		t.Fatalf(
			"saved local account = %q %+v %q",
			name, account, operatorToken,
		)
	}
	for _, path := range []string{
		filepath.Join(home, "config.json"),
		filepath.Join(home, "tokens", "accounts", "default", "owner.token"),
	} {
		assertAccountCreatePrivateTestFile(t, path)
	}
}
