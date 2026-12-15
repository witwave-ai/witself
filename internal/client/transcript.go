package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/activity"
)

// Transcript is one append-only visible interaction thread.
type Transcript struct {
	ID           string          `json:"id"`
	AccountID    string          `json:"account_id"`
	RealmID      string          `json:"realm_id"`
	OwnerAgentID string          `json:"owner_agent_id"`
	ExternalID   string          `json:"external_id,omitempty"`
	Title        string          `json:"title,omitempty"`
	Metadata     json.RawMessage `json:"metadata"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

// TranscriptEntry is one visible turn or explicit system/tool trace, immutable
// except owner-authorized redaction, which replaces body, payload and artifacts
// with a value-free marker and keeps id and sequence.
type TranscriptEntry struct {
	ID                string                    `json:"id"`
	AccountID         string                    `json:"account_id"`
	TranscriptID      string                    `json:"transcript_id"`
	RealmID           string                    `json:"realm_id"`
	RecordedByAgentID string                    `json:"recorded_by_agent_id"`
	Sequence          int64                     `json:"sequence"`
	ExternalID        string                    `json:"external_id,omitempty"`
	Role              string                    `json:"role"`
	Body              string                    `json:"body,omitempty"`
	Payload           json.RawMessage           `json:"payload,omitempty"`
	Model             string                    `json:"model,omitempty"`
	ReplyToEntryID    string                    `json:"reply_to_entry_id,omitempty"`
	Artifacts         json.RawMessage           `json:"artifacts"`
	CreatedAt         time.Time                 `json:"created_at"`
	Redaction         *TranscriptEntryRedaction `json:"redaction,omitempty"`
}

// TranscriptEntryRedaction is the read-only view of an entry's redaction marker.
type TranscriptEntryRedaction struct {
	ReceiptID  string    `json:"receipt_id"`
	RedactedAt time.Time `json:"redacted_at"`
	ReasonCode string    `json:"reason_code"`
}

// TranscriptRedactionEntry describes an entry without exposing its content.
type TranscriptRedactionEntry struct {
	EntryID   string    `json:"entry_id"`
	Sequence  int64     `json:"sequence"`
	Role      string    `json:"role"`
	Kind      string    `json:"kind,omitempty"`
	Redacted  bool      `json:"redacted"`
	CreatedAt time.Time `json:"created_at"`
}

// TranscriptRedactionReceipt is the value-free preview or result of redaction.
type TranscriptRedactionReceipt struct {
	TranscriptID              string                     `json:"transcript_id"`
	FromSequence              int64                      `json:"from_sequence"`
	UntilSequence             int64                      `json:"until_sequence"`
	RedactionSetRevision      string                     `json:"redaction_set_revision"`
	EntryCount                int64                      `json:"entry_count"`
	RedactableCount           int64                      `json:"redactable_count"`
	AlreadyRedactedCount      int64                      `json:"already_redacted_count"`
	PartialCaptureEvent       bool                       `json:"partial_capture_event"`
	MemoryEvidenceCount       int64                      `json:"memory_evidence_count"`
	EvidenceMemoryIDs         []string                   `json:"evidence_memory_ids"`
	CurationRunsToCancel      int64                      `json:"curation_runs_to_cancel"`
	CancelledCurationRunCount int64                      `json:"cancelled_curation_run_count"`
	Entries                   []TranscriptRedactionEntry `json:"entries"`
	ReceiptID                 string                     `json:"receipt_id,omitempty"`
	RedactedCount             int64                      `json:"redacted_count"`
	RedactedAt                *time.Time                 `json:"redacted_at,omitempty"`
	Applied                   bool                       `json:"applied"`
	Replayed                  bool                       `json:"replayed"`
}

// RedactTranscriptEntriesInput selects the exact previewed entry range to redact.
type RedactTranscriptEntriesInput struct {
	TranscriptID                 string
	FromSequence, UntilSequence  int64
	ExpectedRedactionSetRevision string
	IdempotencyKey               string
}

// PreviewRedactTranscriptEntries previews owner-authorized redaction without
// retrieving entry content or sending mutation guards.
func PreviewRedactTranscriptEntries(ctx context.Context, endpoint, token, transcriptID string, from, until int64) (*TranscriptRedactionReceipt, error) {
	body, err := json.Marshal(struct {
		FromSequence  int64 `json:"from_sequence"`
		UntilSequence int64 `json:"until_sequence"`
	}{from, until})
	if err != nil {
		return nil, err
	}
	requestURL := transcriptsURL(endpoint) + "/" + neturl.PathEscape(transcriptID) + "/entries:redact?dry_run=true"
	var out struct {
		Redaction TranscriptRedactionReceipt `json:"redaction"`
	}
	if err := doJSONWithHeaders(ctx, http.MethodPost, requestURL, token, nil, body, &out); err != nil {
		return nil, err
	}
	return &out.Redaction, nil
}

// RedactTranscriptEntries permanently replaces entry content with markers using
// the account owner's operator token and the exact guards returned by a preview.
func RedactTranscriptEntries(ctx context.Context, endpoint, token string, in RedactTranscriptEntriesInput) (*TranscriptRedactionReceipt, error) {
	body, err := json.Marshal(struct {
		FromSequence                 int64  `json:"from_sequence"`
		UntilSequence                int64  `json:"until_sequence"`
		ExpectedRedactionSetRevision string `json:"expected_redaction_set_revision"`
	}{in.FromSequence, in.UntilSequence, in.ExpectedRedactionSetRevision})
	if err != nil {
		return nil, err
	}
	requestURL := transcriptsURL(endpoint) + "/" + neturl.PathEscape(in.TranscriptID) + "/entries:redact"
	var out struct {
		Redaction TranscriptRedactionReceipt `json:"redaction"`
	}
	headers := map[string]string{"Idempotency-Key": in.IdempotencyKey}
	if err := doJSONWithHeaders(ctx, http.MethodPost, requestURL, token, headers, body, &out); err != nil {
		return nil, err
	}
	return &out.Redaction, nil
}

// CreateTranscriptInput carries optional caller metadata for a new transcript.
type CreateTranscriptInput struct {
	ExternalID string          `json:"external_id,omitempty"`
	Title      string          `json:"title,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
}

// AppendTranscriptEntryInput carries one visible turn to append.
type AppendTranscriptEntryInput struct {
	ExternalID        string          `json:"external_id,omitempty"`
	Role              string          `json:"role"`
	Body              string          `json:"body,omitempty"`
	Payload           json.RawMessage `json:"payload,omitempty"`
	Model             string          `json:"model,omitempty"`
	ReplyToEntryID    string          `json:"reply_to_entry_id,omitempty"`
	ReplyToExternalID string          `json:"reply_to_external_id,omitempty"`
}

// TranscriptDetail is a transcript plus its ordered entries.
type TranscriptDetail struct {
	Transcript        Transcript        `json:"transcript"`
	Entries           []TranscriptEntry `json:"entries"`
	NextAfterSequence int64             `json:"next_after_sequence,omitempty"`
}

// TranscriptPageOptions selects one bounded transcript page.
type TranscriptPageOptions struct {
	AfterSequence int64
	Limit         int
	Tail          bool
	Observational bool
}

// CreateTranscript creates a transcript using an agent bearer token.
func CreateTranscript(ctx context.Context, endpoint, token string, in CreateTranscriptInput) (Transcript, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return Transcript{}, err
	}
	var out struct {
		Transcript Transcript `json:"transcript"`
	}
	if err := doJSONWithOptions(ctx, http.MethodPost, transcriptsURL(endpoint), token, body, &out, jsonRequestOptions{preserveHTTPStatus: true}); err != nil {
		return Transcript{}, err
	}
	return out.Transcript, nil
}

// AppendTranscriptEntry records one immutable visible turn.
func AppendTranscriptEntry(ctx context.Context, endpoint, token, transcriptID string, in AppendTranscriptEntryInput) (TranscriptEntry, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return TranscriptEntry{}, err
	}
	var out struct {
		Entry TranscriptEntry `json:"entry"`
	}
	url := transcriptsURL(endpoint) + "/" + neturl.PathEscape(transcriptID) + "/entries"
	if err := doJSON(ctx, http.MethodPost, url, token, body, &out); err != nil {
		return TranscriptEntry{}, err
	}
	return out.Entry, nil
}

// AppendTranscriptEntries records a bounded batch in caller order.
func AppendTranscriptEntries(ctx context.Context, endpoint, token, transcriptID string, inputs []AppendTranscriptEntryInput) ([]TranscriptEntry, error) {
	body, err := json.Marshal(map[string]any{"entries": inputs})
	if err != nil {
		return nil, err
	}
	var out struct {
		Entries []TranscriptEntry `json:"entries"`
	}
	url := transcriptsURL(endpoint) + "/" + neturl.PathEscape(transcriptID) + "/entries:batch"
	if err := doJSONWithOptions(ctx, http.MethodPost, url, token, body, &out, jsonRequestOptions{preserveHTTPStatus: true}); err != nil {
		return nil, err
	}
	return out.Entries, nil
}

// ListTranscripts lists transcripts visible to an agent or operator token.
func ListTranscripts(ctx context.Context, endpoint, token string) ([]Transcript, error) {
	var out struct {
		Transcripts []Transcript `json:"transcripts"`
	}
	if err := doJSON(ctx, http.MethodGet, transcriptsURL(endpoint), token, nil, &out); err != nil {
		return nil, err
	}
	return out.Transcripts, nil
}

// GetTranscript returns one transcript and all entries by following pages.
func GetTranscript(ctx context.Context, endpoint, token, transcriptID string) (TranscriptDetail, error) {
	var out TranscriptDetail
	var after int64
	key := activity.RequestID(ctx)
	if !activity.IsObservation(ctx) && key != "" && !activity.ValidRequestID(key) {
		return TranscriptDetail{}, errors.New("invalid activity request ID")
	}
	for {
		// Derive one bounded page key from the caller's retry scope. With no
		// caller key, doJSON generates a fresh random key for each actual request.
		pageCtx := ctx
		if key != "" && !activity.IsObservation(ctx) {
			digest := sha256.Sum256([]byte("transcript-page\x00" + key + "\x00" + transcriptID + "\x00" + strconv.FormatInt(after, 10)))
			pageCtx = activity.WithRequestID(ctx, hex.EncodeToString(digest[:]))
		}
		page, err := GetTranscriptPage(pageCtx, endpoint, token, transcriptID, TranscriptPageOptions{AfterSequence: after, Limit: 500})
		if err != nil {
			return TranscriptDetail{}, err
		}
		if out.Transcript.ID == "" {
			out.Transcript = page.Transcript
		}
		out.Entries = append(out.Entries, page.Entries...)
		if page.NextAfterSequence == 0 {
			break
		}
		after = page.NextAfterSequence
	}
	return out, nil
}

// GetTranscriptPage returns a bounded forward page or newest tail.
func GetTranscriptPage(ctx context.Context, endpoint, token, transcriptID string, opts TranscriptPageOptions) (TranscriptDetail, error) {
	params := neturl.Values{}
	if opts.AfterSequence > 0 {
		params.Set("after_sequence", strconv.FormatInt(opts.AfterSequence, 10))
	}
	if opts.Limit > 0 {
		params.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Tail {
		params.Set("tail", "true")
	}
	if opts.Observational {
		params.Set("observational", "true")
	}
	url := transcriptsURL(endpoint) + "/" + neturl.PathEscape(transcriptID)
	if encoded := params.Encode(); encoded != "" {
		url += "?" + encoded
	}
	var out TranscriptDetail
	if err := doJSON(ctx, http.MethodGet, url, token, nil, &out); err != nil {
		return TranscriptDetail{}, err
	}
	return out, nil
}

func transcriptsURL(endpoint string) string {
	return strings.TrimRight(endpoint, "/") + "/v1/transcripts"
}
