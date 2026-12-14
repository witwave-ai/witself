package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTranscriptBatchFailureDiagnostic(t *testing.T) {
	const (
		diagnosticPrefix = "witself-server: route=POST /v1/transcripts/{transcript}/entries:batch status=500 class="
		generic500       = "could not append transcript entries"
		transcriptID     = "fixture-transcript"
		externalID       = "fixture-external-id"
		entryBody        = "fixture-entry-body"
		entryPayload     = `{"metadata":"fixture-entry-metadata"}`
		validBody        = `{"entries":[{"external_id":"` + externalID + `","role":"user","body":"` + entryBody + `","payload":` + entryPayload + `}]}`
	)
	wrap := func(cause error) error {
		return fmt.Errorf("fixture error\nfixture forged line\r\n%w", cause)
	}
	badInput := wrap(errors.Join(transcriptBatchDatabaseError("23505"), context.Canceled, ErrConflict, ErrForbidden, ErrNotFound, ErrBadInput))
	other := wrap(errors.New("fixture unknown cause"))

	tests := []struct {
		name          string
		callbackErr   error
		authErr       error
		invalidJSON   bool
		writeFails    bool
		status        int
		message       string
		diagnosticTag string
	}{
		{name: "canceled", callbackErr: wrap(context.Canceled), status: 500, message: generic500, diagnosticTag: "context_canceled"},
		{name: "deadline", callbackErr: wrap(context.DeadlineExceeded), status: 500, message: generic500, diagnosticTag: "context_deadline_exceeded"},
		{name: "redacted_fallback", callbackErr: wrap(ErrTranscriptEntriesRedacted), status: 500, message: generic500, diagnosticTag: "other"},
		{name: "other", callbackErr: other, status: 500, message: generic500, diagnosticTag: "other"},
		{
			name: "mixed_500_causes", status: 500, message: generic500, diagnosticTag: "context_canceled",
			callbackErr: wrap(errors.Join(transcriptBatchDatabaseError("23505"), context.DeadlineExceeded, context.Canceled)),
		},

		{
			name: "deadline_over_database", status: 500, message: generic500, diagnosticTag: "context_deadline_exceeded",
			callbackErr: wrap(errors.Join(transcriptBatchDatabaseError("57014"), context.DeadlineExceeded)),
		},
		{name: "database_unique", callbackErr: wrap(transcriptBatchDatabaseError("23505")), status: 500, message: generic500, diagnosticTag: "database_unique"},
		{name: "database_foreign_key", callbackErr: wrap(transcriptBatchDatabaseError("23503")), status: 500, message: generic500, diagnosticTag: "database_foreign_key"},
		{name: "database_check", callbackErr: wrap(transcriptBatchDatabaseError("23514")), status: 500, message: generic500, diagnosticTag: "database_check"},
		{name: "database_serialization", callbackErr: wrap(transcriptBatchDatabaseError("40001")), status: 500, message: generic500, diagnosticTag: "database_serialization"},
		{name: "database_deadlock", callbackErr: wrap(transcriptBatchDatabaseError("40P01")), status: 500, message: generic500, diagnosticTag: "database_deadlock"},
		{name: "database_query_cancel", callbackErr: wrap(transcriptBatchDatabaseError("57014")), status: 500, message: generic500, diagnosticTag: "database_query_cancel"},
		{name: "database_unknown", callbackErr: wrap(transcriptBatchDatabaseError("22P02")), status: 500, message: generic500, diagnosticTag: "database_other"},
		{
			name: "database_hostile_code", status: 500, message: generic500, diagnosticTag: "database_other",
			callbackErr: wrap(transcriptBatchDatabaseError("23505\nsynthetic diagnostic injection")),
		},
		{name: "failed_diagnostic_write", callbackErr: other, writeFails: true, status: 500, message: generic500, diagnosticTag: "other"},
		{name: "created", status: 201},
		{name: "decode_failure", invalidJSON: true, status: 400, message: "invalid JSON body"},
		{name: "bad_input_precedence", callbackErr: badInput, status: 400, message: badInput.Error()},
		{
			name: "not_found_precedence", status: 404, message: "transcript not found",
			callbackErr: wrap(errors.Join(transcriptBatchDatabaseError("23503"), ErrConflict, ErrForbidden, context.DeadlineExceeded, ErrNotFound)),
		},
		{
			name: "forbidden_precedence", status: 403, message: "transcript access forbidden",
			callbackErr: wrap(errors.Join(transcriptBatchDatabaseError("23514"), ErrConflict, ErrForbidden)),
		},
		{
			name: "conflict", status: 409, message: "a transcript entry external id was reused with different content",
			callbackErr: wrap(errors.Join(transcriptBatchDatabaseError("40001"), ErrConflict)),
		},
		{
			name: "account_move_conflict_precedence", status: 409, message: "a transcript entry external id was reused with different content",
			callbackErr: wrap(errors.Join(context.Canceled, ErrAccountMoveInProgress)),
		},
		{name: "auth_failure", authErr: other, status: 500, message: "internal error"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			body := validBody
			if test.invalidJSON {
				body = validBody[:len(validBody)-1]
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/transcripts/"+transcriptID+"/entries:batch?marker=fixture-query", strings.NewReader(body))
			authValue := strings.Repeat("x", 24)
			req.Header.Set("Authorization", "Bearer "+authValue)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Diagnostic-Test", "fixture-header")
			principal := DomainPrincipal{
				Kind: PrincipalKindAgent, ID: "fixture-agent", AccountID: "fixture-account",
				RealmID: "fixture-realm", AgentName: "fixture-name", AccountStatus: "active",
			}
			authCalls := 0
			auth := func(ctx context.Context, presented string) (DomainPrincipal, bool, error) {
				authCalls++
				if ctx != req.Context() || presented != authValue {
					t.Fatal("authorization input mismatch")
				}
				return principal, test.authErr == nil, test.authErr
			}
			callbackCalls := 0
			appendEntries := func(ctx context.Context, gotPrincipal DomainPrincipal, gotTranscript string, entries []AppendTranscriptEntryRequest) ([]TranscriptEntry, error) {
				callbackCalls++
				if ctx != req.Context() || gotPrincipal != principal || gotTranscript != transcriptID {
					t.Fatal("batch callback context mismatch")
				}
				if len(entries) != 1 || entries[0].ExternalID != externalID || entries[0].Role != "user" ||
					entries[0].Body != entryBody || string(entries[0].Payload) != entryPayload {
					t.Fatal("batch callback entries mismatch")
				}
				return nil, test.callbackErr
			}
			diagnostic := &transcriptBatchDiagnosticWriter{fail: test.writeFails}
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/transcripts/{transcript}/entries:batch", appendTranscriptEntriesHandler(auth, appendEntries, diagnostic))
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, req)

			wantCallbacks := 1
			if test.invalidJSON || test.authErr != nil {
				wantCallbacks = 0
			}
			if authCalls != 1 || callbackCalls != wantCallbacks {
				t.Errorf("auth calls = %d, batch callback calls = %d, want 1 and %d", authCalls, callbackCalls, wantCallbacks)
			}
			if response.Code != test.status {
				t.Errorf("status = %d, want %d", response.Code, test.status)
			}
			if response.Header().Get("Content-Type") != "application/json" {
				t.Error("response content type mismatch")
			}
			wantResponse := `{"entries":[],"schema_version":"witself.v0"}` + "\n"
			if test.status != http.StatusCreated {
				encoded, err := json.Marshal(map[string]string{"error": test.message, "schema_version": "witself.v0"})
				if err != nil {
					t.Fatal("expected response encoding failed")
				}
				wantResponse = string(encoded) + "\n"
			}
			if response.Body.String() != wantResponse {
				t.Error("response bytes mismatch")
			}

			wantWrites := 0
			wantDiagnostic := ""
			if test.diagnosticTag != "" {
				wantWrites = 1
				wantDiagnostic = diagnosticPrefix + test.diagnosticTag + "\n"
			}
			gotDiagnostic := diagnostic.attempted.String()
			if diagnostic.calls != wantWrites || strings.Count(gotDiagnostic, "\n") != wantWrites {
				t.Errorf("diagnostic writes = %d, lines = %d, want %d of each", diagnostic.calls, strings.Count(gotDiagnostic, "\n"), wantWrites)
			}
			if gotDiagnostic != wantDiagnostic {
				t.Error("diagnostic bytes mismatch")
			}
		})
	}
}

type transcriptBatchDatabaseError string

func (e transcriptBatchDatabaseError) Error() string    { return "synthetic database cause" }
func (e transcriptBatchDatabaseError) SQLState() string { return string(e) }

type transcriptBatchDiagnosticWriter struct {
	attempted bytes.Buffer
	calls     int
	fail      bool
}

func (w *transcriptBatchDiagnosticWriter) Write(p []byte) (int, error) {
	w.calls++
	n, _ := w.attempted.Write(p)
	if w.fail {
		return 0, errors.New("fixture diagnostic write failed")
	}
	return n, nil
}
