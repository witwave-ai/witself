// Package client is the witself-server HTTP client used by the witself CLI. It is a
// thin wrapper over the /v1 API; this first slice covers the bootstrap login.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/activity"
)

// ErrUnauthorized wraps 401 responses so callers can distinguish invalid-auth
// (this) from transport failure or 5xx (bare errors from doJSON). Reliable
// discrimination via errors.Is — status-based, not message-based.
var ErrUnauthorized = errors.New("unauthorized")

// ErrForbidden wraps non-feature, non-rate 403 responses while retaining the
// server's safe message and any more specific typed cause.
var ErrForbidden = errors.New("forbidden")

// ErrConflict wraps 409 responses while retaining specific conflict types.
var ErrConflict = errors.New("conflict")

// ErrSecretVaultKeyMismatch identifies the one deterministic create failure
// that is safe for the sealed-secret client to use as proof that the exact
// idempotent request has no canonical receipt and targets a retired AVK epoch.
// Other 409 responses deliberately remain untyped.
var ErrSecretVaultKeyMismatch = errors.New("agent vault key mismatch")

// ErrSecretLimitReached identifies a non-retryable create refusal caused by
// the authenticated owner's retained-secret plan cap.
var ErrSecretLimitReached = errors.New("stored secret limit reached")

// ErrMemoryLimitReached identifies a non-retryable refusal of a net-positive
// active-memory mutation caused by the authenticated owner's plan cap.
var ErrMemoryLimitReached = errors.New("active memory limit reached")

// ErrFactLimitReached identifies a non-retryable refusal of a net-positive
// current-fact mutation caused by the authenticated owner's plan cap.
var ErrFactLimitReached = errors.New("current fact limit reached")

// ErrFeatureNotEnabled identifies a non-retryable account-plan feature
// refusal. Installed clients keep their complete tool surface and use this
// typed error to stop retrying until the account policy changes.
var ErrFeatureNotEnabled = errors.New("feature not enabled")

// ErrAgentEmailAddressConflict is the stable, non-retryable refusal returned
// when an agent's requested canonical email address is permanently reserved.
var ErrAgentEmailAddressConflict = errors.New(
	"agent email address is already reserved; retry with a different --email-agent-segment",
)

// ErrMessageRateLimited identifies a refusal from the shared messaging rate
// budget. Inspect MessageRateLimitError.Retryable before retrying; hard
// structurally impossible debits retain this sentinel for compatibility.
var ErrMessageRateLimited = errors.New("message rate limit reached")

// FeatureNotEnabledError preserves the server-owned feature key and friendly
// response text without carrying account or message data.
type FeatureNotEnabledError struct {
	Feature   string
	Retryable bool
	Message   string
}

func (e *FeatureNotEnabledError) Error() string {
	if e != nil && strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	return ErrFeatureNotEnabled.Error()
}

func (e *FeatureNotEnabledError) Unwrap() error { return ErrFeatureNotEnabled }

// MessageRateLimitError preserves only the server's value-free rate-refusal
// metadata. It never includes account, realm, agent, recipient, or message
// identifiers. RetryAfter is zero whenever Retryable is false.
type MessageRateLimitError struct {
	LimitDimension string
	LimitKey       string
	Scope          string
	Limit          int64
	Used           int64
	Attempted      int64
	WindowSeconds  int64
	RetryAfter     time.Duration
	ResetAt        time.Time
	Source         string
	Retryable      bool
	Message        string
}

func (e *MessageRateLimitError) Error() string {
	if e != nil && strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	return ErrMessageRateLimited.Error()
}

func (e *MessageRateLimitError) Unwrap() error { return ErrMessageRateLimited }

// HTTPStatusError preserves the HTTP status of a server error and wraps the
// decoded error returned by the request.
type HTTPStatusError struct {
	StatusCode int
	cause      error
}

func (e *HTTPStatusError) Error() string {
	if e.cause == nil {
		return "HTTP status error"
	}
	return e.cause.Error()
}

func (e *HTTPStatusError) Unwrap() error { return e.cause }

// APIError preserves one stable, value-free server error code that does not
// have a richer domain-specific client type. HTTP status wrappers still carry
// the broad forbidden/not-found/conflict classification.
type APIError struct {
	Code       string
	Retryable  bool
	RetryAfter time.Duration
	Message    string
}

func (e *APIError) Error() string {
	message := "API request failed"
	if e != nil && strings.TrimSpace(e.Message) != "" {
		message = e.Message
	}
	if e != nil && e.Code == "rate_limited" && e.RetryAfter > 0 {
		message += fmt.Sprintf(" (retry after %d s)", e.RetryAfter/time.Second)
	}
	return message
}

// SecretLimitError preserves the server's value-free capacity snapshot.
type SecretLimitError struct {
	Status SecretLimitStatus
}

func (e *SecretLimitError) Error() string {
	if e == nil || e.Status.Max == nil {
		return ErrSecretLimitReached.Error()
	}
	return fmt.Sprintf("%s: %d/%d retained", ErrSecretLimitReached,
		e.Status.Used, *e.Status.Max)
}
func (e *SecretLimitError) Unwrap() error { return ErrSecretLimitReached }

// MemoryLimitError preserves the server's value-free active-memory capacity
// snapshot so clients can consolidate before retrying a net-positive write.
type MemoryLimitError struct {
	Status MemoryLimitStatus
}

func (e *MemoryLimitError) Error() string {
	if e == nil || e.Status.Max == nil {
		return ErrMemoryLimitReached.Error()
	}
	return fmt.Sprintf("%s: %d/%d active", ErrMemoryLimitReached,
		e.Status.Used, *e.Status.Max)
}

func (e *MemoryLimitError) Unwrap() error { return ErrMemoryLimitReached }

// FactLimitError preserves the server's value-free current-fact capacity
// snapshot so clients can distinguish a blocked create from an allowed update.
type FactLimitError struct {
	Status FactLimitStatus
}

func (e *FactLimitError) Error() string {
	if e == nil || e.Status.Max == nil {
		return ErrFactLimitReached.Error()
	}
	return fmt.Sprintf("%s: %d/%d current", ErrFactLimitReached,
		e.Status.Used, *e.Status.Max)
}

func (e *FactLimitError) Unwrap() error { return ErrFactLimitReached }

// ErrNotFound wraps 404 responses while preserving the server's existing
// human-readable error text. Callers use it for capability-compatible
// fallbacks, such as a new client talking to a pre-activity server.
var ErrNotFound = errors.New("not found")

type notFoundError struct{ cause error }

func (e notFoundError) Error() string { return e.cause.Error() }
func (e notFoundError) Unwrap() []error {
	return []error{ErrNotFound, e.cause}
}

type forbiddenError struct{ cause error }

func (e forbiddenError) Error() string { return e.cause.Error() }
func (e forbiddenError) Unwrap() []error {
	return []error{ErrForbidden, e.cause}
}

type conflictError struct{ cause error }

func (e conflictError) Error() string { return e.cause.Error() }
func (e conflictError) Unwrap() []error {
	return []error{ErrConflict, e.cause}
}

// ErrBadRequest wraps 400 responses while preserving the server's existing
// human-readable error text. Proxies (the local dashboard) use it to surface
// upstream input validation as a client error instead of a gateway fault.
var ErrBadRequest = errors.New("bad request")

type badRequestError struct{ cause error }

func (e badRequestError) Error() string { return e.cause.Error() }
func (e badRequestError) Unwrap() []error {
	return []error{ErrBadRequest, e.cause}
}

// BootstrapResult is the outcome of a bootstrap login.
type BootstrapResult struct {
	OperatorToken string
	OperatorID    string
}

// OperatorTokenResult is returned when an authenticated operator mints another
// operator token. The raw token is shown once.
type OperatorTokenResult struct {
	OperatorToken string
	OperatorID    string
	TokenID       string
	DisplayName   string
	ExpiresAt     string
}

// CuratorTokenResult is the one-time response for a short-lived,
// server-restricted agent credential used by a client-side memory curator.
type CuratorTokenResult struct {
	AgentToken    string    `json:"agent_token"`
	TokenID       string    `json:"token_id"`
	AgentID       string    `json:"agent_id"`
	AgentName     string    `json:"agent_name"`
	AccessProfile string    `json:"access_profile"`
	DisplayName   string    `json:"display_name"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// OperatorToken is safe token metadata returned in operator listings.
type OperatorToken struct {
	ID          string     `json:"id"`
	DisplayName string     `json:"display_name"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
}

// Operator is the API view of an operator principal.
type Operator struct {
	ID          string          `json:"id"`
	DisplayName string          `json:"display_name"`
	Role        string          `json:"role"`
	IsRoot      bool            `json:"is_root"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	Tokens      []OperatorToken `json:"tokens"`
}

// CreateOperatorResult is returned when creating a named operator and its first
// token. The raw token is shown once.
type CreateOperatorResult struct {
	Operator       Operator
	OperatorToken  string
	TokenExpiresAt *time.Time
}

// BootstrapLogin exchanges a bootstrap token for an operator token by POSTing to
// {endpoint}/v1/auth/bootstrap.
func BootstrapLogin(ctx context.Context, endpoint, bootstrapToken string) (*BootstrapResult, error) {
	body, err := json.Marshal(map[string]string{"bootstrap_token": bootstrapToken})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	url := strings.TrimRight(endpoint, "/") + "/v1/auth/bootstrap"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	// Make exactly one exchange. A 307 or 308 could replay the POST body,
	// and Client.Do can echo a malformed Location before CheckRedirect runs.
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if err := credentialRedirectError(resp); err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("invalid or already-used bootstrap token")
	default:
		return nil, fmt.Errorf("login failed: %s", resp.Status)
	}

	var out struct {
		OperatorToken string `json:"operator_token"`
		OperatorID    string `json:"operator_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if out.OperatorToken == "" {
		return nil, fmt.Errorf("server returned no operator token")
	}
	return &BootstrapResult{OperatorToken: out.OperatorToken, OperatorID: out.OperatorID}, nil
}

// Login and verification resend must never repeat a credential at a new
// address. Show only the origin, even if the redirect includes private data.
func credentialRedirectError(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		target, err := resp.Location()
		if err != nil || target.Scheme == "" || target.Host == "" {
			return fmt.Errorf("the server answered with a redirect (%d) without a usable address. Check the server address independently and run again with --endpoint", resp.StatusCode)
		}
		origin := neturl.URL{Scheme: target.Scheme, Host: target.Host}
		return fmt.Errorf("the server answered with a redirect (%d) to %s. Check that address independently and run again with --endpoint", resp.StatusCode, origin.String())
	default:
		return nil
	}
}

// WhoamiOperator is the authenticated operator projection returned by a cell.
// AccountRole is empty for older cells; authorization-sensitive callers must
// fail closed instead of treating that as a permissive legacy role.
type WhoamiOperator struct {
	OperatorID  string
	AccountID   string
	AccountRole string
}

// GetWhoamiOperator resolves an operator token via GET {endpoint}/v1/whoami.
func GetWhoamiOperator(ctx context.Context, endpoint, token string) (WhoamiOperator, error) {
	var out struct {
		Principal struct {
			OperatorID  string `json:"operator_id"`
			AccountID   string `json:"account_id"`
			AccountRole string `json:"account_role"`
		} `json:"principal"`
	}
	url := apiV1Base(endpoint) + "/whoami"
	if err := doJSON(ctx, http.MethodGet, url, token, nil, &out); err != nil {
		return WhoamiOperator{}, err
	}
	if strings.TrimSpace(out.Principal.OperatorID) == "" ||
		strings.TrimSpace(out.Principal.AccountID) == "" {
		return WhoamiOperator{}, fmt.Errorf("server returned no principal")
	}
	return WhoamiOperator{
		OperatorID:  out.Principal.OperatorID,
		AccountID:   out.Principal.AccountID,
		AccountRole: strings.TrimSpace(out.Principal.AccountRole),
	}, nil

}

// Whoami resolves an operator token to its principal ids. It preserves the
// historical two-value API for ordinary identity callers.
func Whoami(ctx context.Context, endpoint, token string) (operatorID, accountID string, err error) {
	p, err := GetWhoamiOperator(ctx, endpoint, token)
	if err != nil {
		return "", "", err
	}
	return p.OperatorID, p.AccountID, nil
}

const defaultJSONRequestTimeout = 15 * time.Second

type jsonRequestOptions struct {
	preserveHTTPStatus bool
}

// doJSON performs an authenticated JSON request and decodes the response into
// out (if non-nil), mapping common statuses to friendly errors.
func doJSON(ctx context.Context, method, url, token string, body []byte, out any) error {
	return doJSONWithHeaders(ctx, method, url, token, nil, body, out)
}

// doJSONWithHeaders is the same as doJSON but lets callers set extra request
// headers (e.g. X-Witself-Email for the CP's optional email hint).
func doJSONWithHeaders(ctx context.Context, method, url, token string, headers map[string]string, body []byte, out any) error {
	return doJSONWithHeadersTimeout(ctx, method, url, token, headers, body, out, defaultJSONRequestTimeout)
}

var accountRateLimitWait = func(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func doJSONWithHeadersTimeout(ctx context.Context, method, url, token string, headers map[string]string, body []byte, out any, timeout time.Duration) error {
	return doJSONRequest(ctx, method, url, token, headers, body, out, timeout, jsonRequestOptions{})
}

func doJSONWithOptions(ctx context.Context, method, url, token string, body []byte, out any, opts jsonRequestOptions) error {
	return doJSONRequest(ctx, method, url, token, nil, body, out, defaultJSONRequestTimeout, opts)
}

func doJSONRequest(ctx context.Context, method, url, token string, headers map[string]string, body []byte, out any, timeout time.Duration, opts jsonRequestOptions) error {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// Activity intent is independent of the legacy observational query flag.
	req.Header.Del(activity.RequestIDHeader)
	req.Header.Del(activity.ObservationHeader)
	if activity.IsObservation(ctx) {
		req.Header.Set(activity.ObservationHeader, "1")
	} else {
		key := activity.RequestID(ctx)
		if key == "" {
			key = activityRetryID(ctx, method, url, body)
		}
		if !activity.ValidRequestID(key) {
			return errors.New("invalid activity request ID")
		}
		req.Header.Set(activity.RequestIDHeader, key)
	}
	// API endpoints are credential audiences, not browser destinations. Never
	// follow redirects: Go may preserve Authorization across same-host and
	// subdomain redirects, and it does not make an HTTPS-to-HTTP downgrade an
	// authorization error. The caller must rediscover and revalidate a changed
	// endpoint explicitly.
	httpClient := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	var resp *http.Response
	for attempt := 0; ; attempt++ {
		request := req.Clone(ctx)
		if body != nil {
			request.Body = io.NopCloser(bytes.NewReader(body))
		}
		resp, err = httpClient.Do(request)
		if err != nil {
			return fmt.Errorf("connect: %w", err)
		}
		if resp.StatusCode != http.StatusTooManyRequests {
			break
		}
		delay, retry := accountRequestRateLimitDelay(resp)
		if !retry || attempt >= 2 || delay > 5*time.Second {
			break
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for account request budget: %w", err)
		}
		// Two waits of at most five seconds bound total waiting to ten seconds.
		delay = max(delay, time.Second)
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay+time.Second {
			break
		}
		if err := accountRateLimitWait(ctx, delay); err != nil {
			return fmt.Errorf("wait for account request budget: %w", err)
		}
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("%w: %w", ErrUnauthorized, responseError(resp, "not authorized (check the token)"))
	case resp.StatusCode == http.StatusConflict:
		return conflictError{cause: responseError(resp, "conflict")}
	case resp.StatusCode == http.StatusNotFound:
		return notFoundError{cause: responseError(resp, "not found")}
	case resp.StatusCode == http.StatusBadRequest:
		return badRequestError{cause: responseError(resp, "bad request")}
	case resp.StatusCode == http.StatusForbidden:
		return forbiddenError{cause: responseError(resp, "forbidden")}
	case resp.StatusCode >= 300:
		cause := responseError(resp, "request failed: "+resp.Status)
		if opts.preserveHTTPStatus && resp.StatusCode >= http.StatusInternalServerError && resp.StatusCode <= 599 {
			return &HTTPStatusError{StatusCode: resp.StatusCode, cause: cause}
		}
		return cause
	}
	if out != nil {
		if bounded, ok := out.(interface{ maxResponseBytes() int64 }); ok {
			limit := bounded.maxResponseBytes()
			body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
			if err != nil || int64(len(body)) > limit {
				return errors.New("invalid bounded response")
			}
			if err := json.Unmarshal(body, out); err != nil {
				return errors.New("invalid bounded response")
			}
			return nil
		}
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// accountRequestRateLimitDelay bounds and closes the refused response before a
// retry. Preserve the bytes for the existing domain-specific error mapping.
func accountRequestRateLimitDelay(resp *http.Response) (time.Duration, bool) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return 0, false
	}
	var out struct {
		Code       string               `json:"code"`
		RetryAfter int64                `json:"retry_after"`
		Details    responseErrorDetails `json:"details"`
		Error      json.RawMessage      `json:"error"`
	}
	if json.Unmarshal(body, &out) != nil {
		return 0, false
	}
	var nested nestedResponseError
	if json.Unmarshal(out.Error, &nested) == nil {
		if out.Code == "" {
			out.Code = nested.Code
		}
		if out.RetryAfter == 0 {
			out.RetryAfter = nested.RetryAfter
		}
		if out.Details == (responseErrorDetails{}) {
			out.Details = nested.Details
		}
	}
	if out.Code != "rate_limited" || out.Details.Scope != "account" ||
		(out.Details.LimitDimension != "account_request_read" && out.Details.LimitDimension != "account_request_write") {
		return 0, false
	}
	return rateLimitRetryAfter(resp, out.RetryAfter), true
}

func rateLimitRetryAfter(resp *http.Response, seconds int64) time.Duration {
	headerSeconds, _ := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("Retry-After")), 10, 64)
	// If the hints disagree, never retry before either advertised window ends.
	return durationFromSeconds(max(seconds, headerSeconds))
}

type responseErrorDetails struct {
	LimitDimension string `json:"limit_dimension"`
	LimitKey       string `json:"limit_key"`
	Scope          string `json:"scope"`
	Limit          int64  `json:"limit"`
	Used           int64  `json:"used"`
	Attempted      int64  `json:"attempted"`
	WindowSeconds  int64  `json:"window_seconds"`
	RetryAfter     int64  `json:"retry_after"`
	ResetAt        string `json:"reset_at"`
	Source         string `json:"source"`
}

type nestedResponseError struct {
	Code       string               `json:"code"`
	Message    string               `json:"message"`
	Feature    string               `json:"feature"`
	Retryable  bool                 `json:"retryable"`
	RetryAfter int64                `json:"retry_after"`
	Details    responseErrorDetails `json:"details"`
}

func isMessageRateErrorDetails(details responseErrorDetails) bool {
	switch {
	case details.LimitDimension == "message_sent" &&
		details.Scope == "agent" &&
		details.LimitKey == "message_sent_per_agent_minute":
		return true
	case details.LimitDimension == "message_delivered" &&
		details.Scope == "realm" &&
		details.LimitKey == "message_delivered_per_realm_minute":
		return true
	case details.LimitDimension == "message_delivered" &&
		details.Scope == "recipient" &&
		details.LimitKey == "message_delivered_per_recipient_minute":
		return true
	case details.LimitDimension == "agent_email_sent" &&
		details.Scope == "account" &&
		details.LimitKey == "agent_email_sent_per_account_minute":
		return true
	case details.LimitDimension == "agent_email_sent" &&
		details.Scope == "account" &&
		details.LimitKey == "agent_email_sent_per_account_day":
		return true
	case details.LimitDimension == "agent_email_sent" &&
		details.Scope == "agent" &&
		details.LimitKey == "agent_email_sent_per_agent_minute":
		return true
	case details.LimitDimension == "agent_email_sent" &&
		details.Scope == "realm" &&
		details.LimitKey == "agent_email_sent_per_realm_minute":
		return true
	case details.LimitDimension == "agent_email_sent" &&
		details.Scope == "recipient" &&
		details.LimitKey == "agent_email_sent_per_recipient_day":
		return true
	default:
		return false
	}
}

func responseError(resp *http.Response, fallback string) error {
	var out struct {
		Error      json.RawMessage      `json:"error"`
		Code       string               `json:"code"`
		Feature    string               `json:"feature"`
		Retryable  bool                 `json:"retryable"`
		RetryAfter int64                `json:"retry_after"`
		Details    responseErrorDetails `json:"details"`
		Limit      MemoryLimitStatus    `json:"limit"`
		// Raw, so a body whose reason or positions have another type
		// still decodes for every other error code.
		Reason        json.RawMessage `json:"reason"`
		ActionOrdinal json.RawMessage `json:"action_ordinal"`
		EvidenceIndex json.RawMessage `json:"evidence_index"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err == nil {
		message := ""
		rawError := bytes.TrimSpace(out.Error)
		if len(rawError) != 0 {
			switch rawError[0] {
			case '"':
				_ = json.Unmarshal(rawError, &message)
			case '{':
				var nested nestedResponseError
				if json.Unmarshal(rawError, &nested) == nil {
					message = nested.Message
					if out.Code == "" {
						out.Code = nested.Code
					}
					if out.Feature == "" {
						out.Feature = nested.Feature
					}
					if !out.Retryable {
						out.Retryable = nested.Retryable
					}
					if out.RetryAfter == 0 {
						out.RetryAfter = nested.RetryAfter
					}
					if out.Details == (responseErrorDetails{}) {
						out.Details = nested.Details
					}
				}
			}
		}
		messageRateDetails := isMessageRateErrorDetails(out.Details)
		transientRateLimit := messageRateDetails &&
			resp.StatusCode == http.StatusTooManyRequests && out.Code == "rate_limited"
		hardRateLimit := messageRateDetails &&
			resp.StatusCode == http.StatusForbidden && out.Code == "limit_exceeded"
		if transientRateLimit || hardRateLimit {
			retryAfter := int64(0)
			if transientRateLimit {
				retryAfter = out.RetryAfter
				if retryAfter <= 0 {
					retryAfter = out.Details.RetryAfter
				}
				if retryAfter <= 0 {
					retryAfter, _ = strconv.ParseInt(strings.TrimSpace(resp.Header.Get("Retry-After")), 10, 64)
				}
			}
			var resetAt time.Time
			if out.Details.ResetAt != "" {
				resetAt, _ = time.Parse(time.RFC3339Nano, out.Details.ResetAt)
			}
			return &MessageRateLimitError{
				LimitDimension: out.Details.LimitDimension,
				LimitKey:       out.Details.LimitKey,
				Scope:          out.Details.Scope,
				Limit:          out.Details.Limit,
				Used:           out.Details.Used,
				Attempted:      out.Details.Attempted,
				WindowSeconds:  out.Details.WindowSeconds,
				RetryAfter:     durationFromSeconds(retryAfter),
				ResetAt:        resetAt,
				Source:         out.Details.Source,
				Retryable:      transientRateLimit,
				Message:        message,
			}
		}
		if resp.StatusCode == http.StatusConflict &&
			recognizedBillingMutationErrorCode(out.Code) {
			retryAfter := out.RetryAfter
			if retryAfter <= 0 {
				retryAfter, _ = strconv.ParseInt(
					strings.TrimSpace(resp.Header.Get("Retry-After")), 10, 64)
			}
			return &BillingMutationError{
				Code:       out.Code,
				Retryable:  out.Retryable,
				RetryAfter: durationFromSeconds(retryAfter),
				Message:    message,
			}
		}
		if resp.StatusCode == http.StatusConflict &&
			out.Code == "agent_email_address_conflict" {
			return fmt.Errorf("%w", ErrAgentEmailAddressConflict)
		}
		if resp.StatusCode == http.StatusConflict && out.Code == "memory_curation_conflict" {
			return newMemoryCurationConflictError(out.Reason, out.ActionOrdinal, out.EvidenceIndex)
		}
		if message == "" {
			return fmt.Errorf("%s", fallback)
		}
		if resp.StatusCode == http.StatusConflict && out.Code == "secret_vault_key_mismatch" {
			return fmt.Errorf("%w", ErrSecretVaultKeyMismatch)
		}
		if resp.StatusCode == http.StatusForbidden && out.Code == "stored_secret_limit_reached" {
			return &SecretLimitError{Status: SecretLimitStatus{
				Used: out.Limit.Used, Max: out.Limit.Max, Remaining: out.Limit.Remaining,
				Unlimited: out.Limit.Unlimited, OverLimit: out.Limit.OverLimit,
			}}
		}
		if resp.StatusCode == http.StatusForbidden && out.Code == "stored_memory_limit_reached" {
			return &MemoryLimitError{Status: out.Limit}
		}
		if resp.StatusCode == http.StatusForbidden && out.Code == "stored_fact_limit_reached" {
			return &FactLimitError{Status: out.Limit}
		}
		if resp.StatusCode == http.StatusForbidden && out.Code == "feature_not_enabled" {
			return &FeatureNotEnabledError{
				Feature: out.Feature, Retryable: out.Retryable, Message: message,
			}
		}
		if strings.TrimSpace(out.Code) != "" {
			retryAfter := durationFromSeconds(out.RetryAfter)
			if out.Code == "rate_limited" {
				retryAfter = rateLimitRetryAfter(resp, out.RetryAfter)
			}
			return &APIError{
				Code: out.Code, Retryable: out.Retryable, RetryAfter: retryAfter, Message: message,
			}
		}
		return fmt.Errorf("%s", message)
	}
	return fmt.Errorf("%s", fallback)
}

func durationFromSeconds(seconds int64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	const maxDurationSeconds = int64((1<<63 - 1) / int64(time.Second))
	if seconds > maxDurationSeconds {
		return time.Duration(1<<63 - 1)
	}
	return time.Duration(seconds) * time.Second
}

// Realm is the API view of a realm.
type Realm struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// RealmCloseResult is the control plane's durable managed-realm retirement
// status. Complete=false means the exact operation is stored and an alarm will
// continue it; replaying the same key advances it or returns the same terminal
// receipt. Until the cell is fenced the operation can still end because the
// realm turned out not to be empty. The realm then stays, and the same key
// starts a new operation.
type RealmCloseResult struct {
	SchemaVersion string `json:"schema_version"`
	AccountID     string `json:"account_id"`
	RealmID       string `json:"realm_id"`
	Complete      bool   `json:"complete"`
	Phase         string `json:"phase,omitempty"`
}

// CreateRealm creates a realm via POST {endpoint}/v1/realms.
func CreateRealm(ctx context.Context, endpoint, token, name string) (*Realm, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return nil, err
	}
	var out struct {
		Realm Realm `json:"realm"`
	}
	if err := doJSON(ctx, http.MethodPost, realmsURL(endpoint), token, body, &out); err != nil {
		return nil, err
	}
	return &out.Realm, nil
}

// ListRealms lists realms via GET {endpoint}/v1/realms.
func ListRealms(ctx context.Context, endpoint, token string) ([]Realm, error) {
	var out struct {
		Realms []Realm `json:"realms"`
	}
	if err := doJSON(ctx, http.MethodGet, realmsURL(endpoint), token, nil, &out); err != nil {
		return nil, err
	}
	return out.Realms, nil
}

// DeleteRealm soft-deletes an empty realm via DELETE {endpoint}/v1/realms/{realm}.
func DeleteRealm(ctx context.Context, endpoint, token, realmID string) error {
	return doJSON(ctx, http.MethodDelete, realmsURL(endpoint)+"/"+realmID, token, nil, nil)
}

// CloseManagedRealm retires the canonical email route before the owning cell
// soft-deletes the realm. Both 202 convergence and 200 completion are valid
// responses; idempotencyKey must remain stable across retries.
func CloseManagedRealm(
	ctx context.Context,
	controlPlane, token, accountID, realmID, idempotencyKey string,
) (*RealmCloseResult, error) {
	if strings.TrimSpace(idempotencyKey) == "" {
		return nil, fmt.Errorf("realm close idempotency key is required")
	}
	body, err := json.Marshal(map[string]string{
		"idempotency_key": idempotencyKey,
	})
	if err != nil {
		return nil, err
	}
	requestURL := strings.TrimRight(controlPlane, "/") + "/v1/accounts/" +
		neturl.PathEscape(accountID) + "/realms/" +
		neturl.PathEscape(realmID) + ":close"
	var out RealmCloseResult
	if err := doJSON(ctx, http.MethodPost, requestURL, token, body, &out); err != nil {
		return nil, err
	}
	if out.AccountID != accountID || out.RealmID != realmID {
		return nil, fmt.Errorf("control plane returned a mismatched realm close receipt")
	}
	return &out, nil
}

func realmsURL(endpoint string) string {
	return strings.TrimRight(endpoint, "/") + "/v1/realms"
}

// Event is the API view of one account_events row.
type Event struct {
	ID         string          `json:"id"`
	AccountID  string          `json:"account_id"`
	OccurredAt time.Time       `json:"occurred_at"`
	ActorKind  string          `json:"actor_kind"`
	ActorID    string          `json:"actor_id,omitempty"`
	Verb       string          `json:"verb"`
	Metadata   json.RawMessage `json:"metadata"`
}

// EventsPage is the response shape of GET /v1/account/events.
type EventsPage struct {
	Events     []Event `json:"events"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

// EventsQuery constrains a ListAccountEvents call. All fields are
// optional. Empty verb means any verb; zero Limit uses the server's
// default (50); empty Cursor starts from the newest event.
type EventsQuery struct {
	Since  *time.Time
	Until  *time.Time
	Verb   string
	Limit  int
	Cursor string
}

// ListAccountEvents fetches one page of the owner's audit trail.
// Non-owner tokens are refused with a 403; the caller must be the owner
// of the account behind the token.
func ListAccountEvents(ctx context.Context, endpoint, token string, q EventsQuery) (EventsPage, error) {
	url := strings.TrimRight(endpoint, "/") + "/v1/account/events"
	params := neturl.Values{}
	if q.Since != nil {
		params.Set("since", q.Since.UTC().Format(time.RFC3339))
	}
	if q.Until != nil {
		params.Set("until", q.Until.UTC().Format(time.RFC3339))
	}
	if q.Verb != "" {
		params.Set("verb", q.Verb)
	}
	if q.Limit > 0 {
		params.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Cursor != "" {
		params.Set("after", q.Cursor)
	}
	if len(params) > 0 {
		url += "?" + params.Encode()
	}
	var page EventsPage
	if err := doJSON(ctx, http.MethodGet, url, token, nil, &page); err != nil {
		return EventsPage{}, err
	}
	return page, nil
}

// Agent is the API view of an agent.
type Agent struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CreateAgent creates an agent in a realm via POST {endpoint}/v1/realms/{realm}/agents.
func CreateAgent(ctx context.Context, endpoint, token, realmID, name string) (*Agent, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return nil, err
	}
	return createAgentRequest(ctx, agentsURL(endpoint, realmID), token, body)
}

// CreateAgentWithEmailSegment uses the v0.0.241-only mutation route to supply
// an explicit canonical email agent segment. Older servers return 404 before
// mutation instead of silently ignoring the new field.
func CreateAgentWithEmailSegment(
	ctx context.Context,
	endpoint, token, realmID, name, emailAgentSegment string,
) (*Agent, error) {
	body, err := json.Marshal(map[string]string{
		"name": name, "email_agent_segment": emailAgentSegment,
	})
	if err != nil {
		return nil, err
	}
	return createAgentRequest(
		ctx, agentsWithEmailSegmentURL(endpoint, realmID), token, body,
	)
}

func createAgentRequest(
	ctx context.Context,
	url, token string,
	body []byte,
) (*Agent, error) {
	var out struct {
		Agent Agent `json:"agent"`
	}
	if err := doJSON(ctx, http.MethodPost, url, token, body, &out); err != nil {
		return nil, err
	}
	return &out.Agent, nil
}

// ListAgents lists a realm's agents via GET {endpoint}/v1/realms/{realm}/agents.
func ListAgents(ctx context.Context, endpoint, token, realmID string) ([]Agent, error) {
	var out struct {
		Agents []Agent `json:"agents"`
	}
	if err := doJSON(ctx, http.MethodGet, agentsURL(endpoint, realmID), token, nil, &out); err != nil {
		return nil, err
	}
	return out.Agents, nil
}

func agentsURL(endpoint, realmID string) string {
	return strings.TrimRight(endpoint, "/") + "/v1/realms/" + realmID + "/agents"
}

func agentsWithEmailSegmentURL(endpoint, realmID string) string {
	return agentsURL(endpoint, realmID) + ":with-email-segment"
}

// CreateAgentToken mints an agent token via POST {endpoint}/v1/agents/{agent}/tokens.
// agentName is empty when the cell predates the field.
func CreateAgentToken(ctx context.Context, endpoint, token, agentID string) (agentToken, tokenID, agentName string, err error) {
	var out struct {
		AgentToken string `json:"agent_token"`
		TokenID    string `json:"token_id"`
		AgentName  string `json:"agent_name"`
	}
	url := strings.TrimRight(endpoint, "/") + "/v1/agents/" + agentID + "/tokens"
	if err := doJSON(ctx, http.MethodPost, url, token, []byte("{}"), &out); err != nil {
		return "", "", "", err
	}
	if out.AgentToken == "" {
		return "", "", "", fmt.Errorf("server returned no token")
	}
	return out.AgentToken, out.TokenID, out.AgentName, nil
}

// CreateCuratorToken mints a bounded, expiring curator credential. The
// operator token authorizes issuance; the returned agent token is shown once.
func CreateCuratorToken(
	ctx context.Context,
	endpoint, operatorToken, agentID, accessProfile, displayName, ttl string,
) (*CuratorTokenResult, error) {
	body, err := json.Marshal(map[string]string{
		"access_profile": accessProfile,
		"display_name":   displayName,
		"ttl":            ttl,
	})
	if err != nil {
		return nil, err
	}
	var out CuratorTokenResult
	url := strings.TrimRight(endpoint, "/") + "/v1/agents/" + agentID + "/curator-tokens"
	if err := doJSON(ctx, http.MethodPost, url, operatorToken, body, &out); err != nil {
		return nil, err
	}
	if out.AgentToken == "" || out.TokenID == "" || out.AccessProfile == "" || out.ExpiresAt.IsZero() {
		return nil, fmt.Errorf("server returned an incomplete curator token")
	}
	return &out, nil
}

// RenameAccount changes the account's server-side display name (owner-only)
// via POST {endpoint}/v1/account:rename.
func RenameAccount(ctx context.Context, endpoint, token, displayName string) error {
	body, err := json.Marshal(map[string]string{"display_name": displayName})
	if err != nil {
		return err
	}
	url := strings.TrimRight(endpoint, "/") + "/v1/account:rename"
	return doJSON(ctx, http.MethodPost, url, token, body, nil)
}

// SuspendAccount freezes every write on the account (owner-initiated). reason
// is optional free-text metadata for the owner's bookkeeping.
func SuspendAccount(ctx context.Context, endpoint, token, reason string) error {
	body, err := json.Marshal(map[string]string{"reason": reason})
	if err != nil {
		return err
	}
	url := strings.TrimRight(endpoint, "/") + "/v1/account:suspend"
	return doJSON(ctx, http.MethodPost, url, token, body, nil)
}

// ResumeAccount un-suspends an owner-initiated suspension.
func ResumeAccount(ctx context.Context, endpoint, token string) error {
	url := strings.TrimRight(endpoint, "/") + "/v1/account:resume"
	return doJSON(ctx, http.MethodPost, url, token, []byte("{}"), nil)
}

// DeleteAgent soft-deletes an agent and revokes its tokens.
func DeleteAgent(ctx context.Context, endpoint, token, realmID, agentID string) error {
	return doJSON(ctx, http.MethodDelete, agentsURL(endpoint, realmID)+"/"+agentID, token, nil, nil)
}

// CreateOperatorToken mints another token for the authenticated operator.
func CreateOperatorToken(ctx context.Context, endpoint, token, displayName, ttl string) (*OperatorTokenResult, error) {
	body := map[string]string{}
	if displayName != "" {
		body["display_name"] = displayName
	}
	if ttl != "" {
		body["ttl"] = ttl
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var out struct {
		OperatorToken string `json:"operator_token"`
		OperatorID    string `json:"operator_id"`
		TokenID       string `json:"token_id"`
		DisplayName   string `json:"display_name,omitempty"`
		ExpiresAt     string `json:"expires_at,omitempty"`
	}
	url := strings.TrimRight(endpoint, "/") + "/v1/operators/self/tokens"
	if err := doJSON(ctx, http.MethodPost, url, token, raw, &out); err != nil {
		return nil, err
	}
	if out.OperatorToken == "" {
		return nil, fmt.Errorf("server returned no token")
	}
	return &OperatorTokenResult{
		OperatorToken: out.OperatorToken,
		OperatorID:    out.OperatorID,
		TokenID:       out.TokenID,
		DisplayName:   out.DisplayName,
		ExpiresAt:     out.ExpiresAt,
	}, nil
}

// ListOperators lists current operators for the authenticated account.
func ListOperators(ctx context.Context, endpoint, token string) ([]Operator, error) {
	var out struct {
		Operators []Operator `json:"operators"`
	}
	if err := doJSON(ctx, http.MethodGet, operatorsURL(endpoint), token, nil, &out); err != nil {
		return nil, err
	}
	return out.Operators, nil
}

// CreateOperator creates a named operator and returns its first token once.
func CreateOperator(ctx context.Context, endpoint, token, displayName, tokenDisplayName, ttl string) (*CreateOperatorResult, error) {
	body := map[string]string{"display_name": displayName}
	if tokenDisplayName != "" {
		body["token_display_name"] = tokenDisplayName
	}
	if ttl != "" {
		body["ttl"] = ttl
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var out struct {
		Operator       Operator   `json:"operator"`
		OperatorToken  string     `json:"operator_token"`
		TokenExpiresAt *time.Time `json:"token_expires_at,omitempty"`
	}
	if err := doJSON(ctx, http.MethodPost, operatorsURL(endpoint), token, raw, &out); err != nil {
		return nil, err
	}
	if out.OperatorToken == "" {
		return nil, fmt.Errorf("server returned no operator token")
	}
	return &CreateOperatorResult{
		Operator:       out.Operator,
		OperatorToken:  out.OperatorToken,
		TokenExpiresAt: out.TokenExpiresAt,
	}, nil
}

// DeleteOperator soft-deletes another operator and revokes its tokens.
func DeleteOperator(ctx context.Context, endpoint, token, operatorID string) error {
	return doJSON(ctx, http.MethodDelete, operatorsURL(endpoint)+"/"+operatorID, token, nil, nil)
}

// RevokeToken immediately revokes a live operator or agent token by token id.
func RevokeToken(ctx context.Context, endpoint, token, tokenID string) error {
	url := strings.TrimRight(endpoint, "/") + "/v1/tokens/" + tokenID + ":revoke"
	return doJSON(ctx, http.MethodPost, url, token, []byte("{}"), nil)
}

func operatorsURL(endpoint string) string {
	return strings.TrimRight(endpoint, "/") + "/v1/operators"
}

// SupportTicket is the API view of a support_tickets row returned by the
// tenant-side endpoints. Field shape matches the server's
// server.SupportTicket exactly so callers can render it directly.
type SupportTicket struct {
	ID              string          `json:"id"`
	AccountID       string          `json:"account_id"`
	OpenedAt        time.Time       `json:"opened_at"`
	OpenedByKind    string          `json:"opened_by_kind"`
	OpenedByID      string          `json:"opened_by_id"`
	Subject         string          `json:"subject"`
	Category        string          `json:"category"`
	State           string          `json:"state"`
	Priority        string          `json:"priority"`
	FirstResponseAt *time.Time      `json:"first_response_at,omitempty"`
	ResolvedAt      *time.Time      `json:"resolved_at,omitempty"`
	ClosedAt        *time.Time      `json:"closed_at,omitempty"`
	LastActivityAt  time.Time       `json:"last_activity_at"`
	LastMessageID   string          `json:"last_message_id,omitempty"`
	Correlation     json.RawMessage `json:"correlation"`
	Metadata        json.RawMessage `json:"metadata"`
}

// SupportTicketMessage is the API view of a support_ticket_messages row.
type SupportTicketMessage struct {
	ID          string          `json:"id"`
	TicketID    string          `json:"ticket_id"`
	AccountID   string          `json:"account_id"`
	PostedAt    time.Time       `json:"posted_at"`
	AuthorKind  string          `json:"author_kind"`
	AuthorID    string          `json:"author_id,omitempty"`
	Body        string          `json:"body"`
	Attachments json.RawMessage `json:"attachments"`
	Metadata    json.RawMessage `json:"metadata"`
}

// OpenTicketInput is the request payload for OpenSupportTicket. Category
// and Priority default server-side to "other" and "normal" when empty.
type OpenTicketInput struct {
	Subject  string `json:"subject"`
	Category string `json:"category,omitempty"`
	Priority string `json:"priority,omitempty"`
	Body     string `json:"body"`
}

// OpenTicketResult is the response from POST /v1/support/tickets: the
// new ticket AND the opener's initial message (server has already
// stored the description as the first message row).
type OpenTicketResult struct {
	Ticket         SupportTicket        `json:"ticket"`
	InitialMessage SupportTicketMessage `json:"initial_message"`
}

// OpenSupportTicket creates a new ticket on the caller's account.
func OpenSupportTicket(ctx context.Context, endpoint, token string, in OpenTicketInput) (*OpenTicketResult, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	url := strings.TrimRight(endpoint, "/") + "/v1/support/tickets"
	var out OpenTicketResult
	if err := doJSON(ctx, http.MethodPost, url, token, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListSupportTickets returns every ticket on the caller's account,
// newest activity first.
func ListSupportTickets(ctx context.Context, endpoint, token string) ([]SupportTicket, error) {
	url := strings.TrimRight(endpoint, "/") + "/v1/support/tickets"
	var out struct {
		Tickets []SupportTicket `json:"tickets"`
	}
	if err := doJSON(ctx, http.MethodGet, url, token, nil, &out); err != nil {
		return nil, err
	}
	return out.Tickets, nil
}

// GetSupportTicketResult carries a ticket plus its full message thread.
type GetSupportTicketResult struct {
	Ticket   SupportTicket          `json:"ticket"`
	Messages []SupportTicketMessage `json:"messages"`
}

// GetSupportTicket reads one ticket + all its messages in
// chronological order.
func GetSupportTicket(ctx context.Context, endpoint, token, ticketID string) (*GetSupportTicketResult, error) {
	url := strings.TrimRight(endpoint, "/") + "/v1/support/tickets/" + ticketID
	var out GetSupportTicketResult
	if err := doJSON(ctx, http.MethodGet, url, token, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReplyToSupportTicket appends a message from the authenticated
// operator; the ticket state transitions back to awaiting_admin
// server-side.
func ReplyToSupportTicket(ctx context.Context, endpoint, token, ticketID, body string) (*SupportTicketMessage, error) {
	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return nil, err
	}
	url := strings.TrimRight(endpoint, "/") + "/v1/support/tickets/" + ticketID + "/messages"
	var out struct {
		Message SupportTicketMessage `json:"message"`
	}
	if err := doJSON(ctx, http.MethodPost, url, token, payload, &out); err != nil {
		return nil, err
	}
	return &out.Message, nil
}

// ChangeSupportTicketState transitions the ticket to newState. The
// legal set is enforced server-side; an unknown/unreachable state
// returns 409.
func ChangeSupportTicketState(ctx context.Context, endpoint, token, ticketID, newState string) (*SupportTicket, error) {
	body, err := json.Marshal(map[string]string{"state": newState})
	if err != nil {
		return nil, err
	}
	url := strings.TrimRight(endpoint, "/") + "/v1/support/tickets/" + ticketID + "/state"
	var out struct {
		Ticket SupportTicket `json:"ticket"`
	}
	if err := doJSON(ctx, http.MethodPatch, url, token, body, &out); err != nil {
		return nil, err
	}
	return &out.Ticket, nil
}
