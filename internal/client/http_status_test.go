package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/activity"
)

func TestTranscriptRequestsPreserveHTTPStatusThroughErrorShapes(t *testing.T) {
	const endpoint = "https://transcript-status.invalid"
	const transcriptID = "synthetic"
	const codedBody = `{"code":"502","error":"upstream returned 500","retryable":true,"retry_after":7}`
	codedAPI := &APIError{Code: "502", Retryable: true, RetryAfter: 7 * time.Second, Message: "upstream returned 500"}
	methods := []struct {
		name string
		call func(context.Context) error
	}{
		{"create", func(ctx context.Context) error {
			_, err := CreateTranscript(ctx, endpoint, "", CreateTranscriptInput{})
			return err
		}},
		{"batch", func(ctx context.Context) error {
			_, err := AppendTranscriptEntries(ctx, endpoint, "", transcriptID, []AppendTranscriptEntryInput{{}})
			return err
		}},
		{"activity", func(ctx context.Context) error {
			_, err := TouchAgentActivity(ctx, endpoint, "", AgentActivityInput{})
			return err
		}},
	}
	cases := []struct {
		name       string
		status     int
		body       string
		cancel     bool
		wantStatus int
		wantText   string
		wantAPI    *APIError
		wantIs     error
	}{
		{name: "generic_500", status: 500, wantStatus: 500, wantText: "request failed: 500 Internal Server Error"},
		{name: "generic_502", status: 502, body: `{"error":"gateway unavailable"}`, wantStatus: 502, wantText: "gateway unavailable"},
		{name: "coded_503", status: 503, body: codedBody, wantStatus: 503, wantText: "upstream returned 500", wantAPI: codedAPI},
		{name: "malformed_504", status: 504, body: `{`, wantStatus: 504, wantText: "request failed: 504 Gateway Timeout"},
		{name: "plain_599", status: 599, body: "plain text", wantStatus: 599, wantText: "request failed: 599 Fixture Status"},
		{name: "canceled_with_503", status: 503, body: codedBody, cancel: true, wantStatus: 503, wantText: "upstream returned 500", wantAPI: codedAPI},
		{name: "canceled_without_response", cancel: true, wantIs: context.Canceled},
		{name: "malformed_success", status: 200, body: `{`, wantText: "decode response: unexpected EOF", wantIs: io.ErrUnexpectedEOF},
		{name: "below_range_499", status: 499, body: codedBody, wantText: "upstream returned 500", wantAPI: codedAPI},
		{name: "above_range_600", status: 600, body: codedBody, wantText: "upstream returned 500", wantAPI: codedAPI},
		{name: "bad_request_400", status: 400, body: `{"error":"invalid request"}`, wantText: "invalid request", wantIs: ErrBadRequest},
		{name: "not_found_404", status: 404, wantText: "not found", wantIs: ErrNotFound},
		{name: "conflict_409", status: 409, wantText: "conflict", wantIs: ErrConflict},
		{
			name: "terminal_429", status: 429, body: `{"code":"rate_limited","error":"limited","retryable":true,"retry_after":2}`,
			wantText: "limited (retry after 2 s)",
			wantAPI:  &APIError{Code: "rate_limited", Retryable: true, RetryAfter: 2 * time.Second, Message: "limited"},
		},
	}
	for _, method := range methods {
		t.Run(method.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					waits := recordAccountRetryWaits(t)
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					attempts := 0
					installStatusTestTransport(t, func(req *http.Request) (*http.Response, error) {
						_ = req.Body.Close()
						attempts++
						if tc.cancel {
							cancel()
						}
						if tc.status == 0 {
							return nil, context.Canceled
						}
						return statusTestResponse(tc.status, tc.body), nil
					})
					err := method.call(ctx)
					checkStatusTestError(t, err, tc.wantStatus, tc.wantText, tc.wantAPI)
					if tc.status == http.StatusTooManyRequests {
						if _, ok := err.(*APIError); !ok {
							t.Fatal("terminal 429 lost its original concrete error type")
						}
					}
					if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
						t.Fatal("missing original sentinel or decode cause")
					}
					if tc.cancel && tc.status != 0 && errors.Is(err, context.Canceled) {
						t.Fatal("readable terminal response was replaced by cancellation")
					}
					if attempts != 1 || len(*waits) != 0 {
						t.Fatalf("got %d attempts and %d waits, want one attempt and zero waits", attempts, len(*waits))
					}
				})
			}
		})
	}

	t.Run("unselected_single_append", func(t *testing.T) {
		waits := recordAccountRetryWaits(t)
		ctx := WithActivityRetryScope(context.Background())
		attempts := 0
		installStatusTestTransport(t, func(req *http.Request) (*http.Response, error) {
			_ = req.Body.Close()
			attempts++
			return statusTestResponse(503, codedBody), nil
		})
		_, err := AppendTranscriptEntries(ctx, endpoint, "", transcriptID, []AppendTranscriptEntryInput{{}})
		checkStatusTestError(t, err, 503, "upstream returned 500", codedAPI)
		_, err = AppendTranscriptEntry(ctx, endpoint, "", transcriptID, AppendTranscriptEntryInput{})
		checkStatusTestError(t, err, 0, "upstream returned 500", codedAPI)
		if _, ok := err.(*APIError); !ok {
			t.Fatal("unselected append lost its original concrete error type")
		}
		if attempts != 2 || len(*waits) != 0 {
			t.Fatalf("got %d attempts and %d waits, want two attempts and zero waits", attempts, len(*waits))
		}
	})

	for _, tc := range []struct {
		name     string
		statuses []int
		waits    []time.Duration
	}{
		{name: "account_shaped_503", statuses: []int{503}},
		{name: "account_429_then_503", statuses: []int{429, 503}, waits: []time.Duration{time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waits := recordAccountRetryWaits(t)
			ctx := WithActivityRetryScope(context.Background())
			refusal := accountRetryRefusal(t, "account_request_write", 1)
			attempts := 0
			var firstBody []byte
			var firstID string
			installStatusTestTransport(t, func(req *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(req.Body)
				_ = req.Body.Close()
				if attempts >= len(tc.statuses) {
					t.Fatal("unexpected extra attempt")
				}
				if err != nil || len(body) == 0 {
					t.Fatal("request body was unreadable or empty")
				}
				id := req.Header.Get(activity.RequestIDHeader)
				if !activity.ValidRequestID(id) {
					t.Fatal("invalid activity request ID")
				}
				if attempts == 0 {
					firstBody, firstID = body, id
				} else if !bytes.Equal(firstBody, body) || firstID != id {
					t.Fatal("retry changed the body or activity request ID")
				}
				status := tc.statuses[attempts]
				attempts++
				return statusTestResponse(status, refusal), nil
			})
			_, err := TouchAgentActivity(ctx, endpoint, "", AgentActivityInput{})
			checkStatusTestError(t, err, 503, "account request budget exhausted (retry after 1 s)", &APIError{
				Code: "rate_limited", Retryable: true, RetryAfter: time.Second, Message: "account request budget exhausted",
			})
			if attempts != len(tc.statuses) || !reflect.DeepEqual(*waits, tc.waits) {
				t.Fatalf("unexpected attempt count or wait schedule, got %d attempts and %d waits", attempts, len(*waits))
			}
		})
	}
}

func installStatusTestTransport(t *testing.T, fn accountRetryRoundTripFunc) {
	t.Helper()
	previous := http.DefaultTransport
	http.DefaultTransport = fn
	t.Cleanup(func() { http.DefaultTransport = previous })
}

func statusTestResponse(code int, body string) *http.Response {
	text := http.StatusText(code)
	if text == "" {
		text = "Fixture Status"
	}
	return &http.Response{
		StatusCode: code,
		Status:     fmt.Sprintf("%d %s", code, text),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func checkStatusTestError(t *testing.T, err error, wantStatus int, wantText string, wantAPI *APIError) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	if wantText != "" && err.Error() != wantText {
		t.Fatal("legacy error display changed")
	}
	wrapped := fmt.Errorf("outer: %w", err)
	var statusErr *HTTPStatusError
	classified := errors.As(wrapped, &statusErr)
	if wantStatus == 0 && classified {
		t.Fatal("unexpected HTTP status classification")
	}
	var cause error
	if wantStatus != 0 {
		if !classified {
			t.Fatalf("missing HTTP status classification, want %d", wantStatus)
		}
		if statusErr.StatusCode != wantStatus {
			t.Fatalf("got HTTP status %d, want %d", statusErr.StatusCode, wantStatus)
		}
		cause = errors.Unwrap(statusErr)
		if cause == nil || cause.Error() != wantText || !errors.Is(wrapped, cause) {
			t.Fatal("original decoded cause was not preserved through wrapping")
		}
	}
	var apiErr *APIError
	if wantAPI != nil {
		if !errors.As(wrapped, &apiErr) || *apiErr != *wantAPI {
			t.Fatal("original API error type or metadata changed")
		}
		if classified && cause != apiErr {
			t.Fatal("status error does not directly wrap the original API error")
		}
	} else if classified && reflect.TypeOf(cause) != reflect.TypeOf(errors.New("")) {
		t.Fatal("original generic error type changed")
	}
}

func TestHTTPStatusErrorZeroValue(t *testing.T) {
	var status HTTPStatusError
	if status.StatusCode != 0 || status.cause != nil {
		t.Fatal("zero-value status error has unexpected state")
	}
	if status.Error() != "HTTP status error" {
		t.Error("zero-value status error lacks a fixed diagnostic")
	}
	if errors.Unwrap(&status) != nil {
		t.Error("zero-value status error has an unwrap cause")
	}
}
