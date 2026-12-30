package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const (
	http_response_bytes_max  uint64 = 1 << 20
	http_error_bytes_max     int64  = 16 << 10
	stream_total_bytes_max   uint64 = 32 << 20
	sse_event_bytes_max      uint32 = 1 << 20
	tool_calls_max           uint32 = 32
	tool_call_args_bytes_max uint32 = 64 << 10
	model_id_bytes_max       uint32 = 256
	retry_attempts_default   uint32 = 3
	retry_delay_ms_base      uint32 = 250
	retry_delay_ms_max       uint32 = 4_000
	models_timeout_ms_max    uint32 = 10_000
)

// ErrEndpointUnreachable marks a request that never got an answer at all: a
// local server that is not running, or a host that refused the connection. It
// is kept separate from a provider that answered with an error, so a local
// endpoint that is simply down reads as an expected state rather than a
// broken catalog.
var ErrEndpointUnreachable = errors.New("provider endpoint unreachable")

type retryPolicy struct {
	attempts     uint32
	delay_ms     uint32
	delay_ms_max uint32
}

func defaultRetryPolicy() retryPolicy {
	return retryPolicy{
		attempts:     retry_attempts_default,
		delay_ms:     retry_delay_ms_base,
		delay_ms_max: retry_delay_ms_max,
	}
}

func NormalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("provider base URL must be a valid http or https URL")
	}
	return trimmed, nil
}

// doWithRetryAndAuth is the retry loop plus a one-shot credential refresh on
// 401. An OAuth access token can expire between rounds of a long session, so
// the first 401 is treated as "the bearer is stale": ask the credential source
// to refresh the bearer that was refused and replay the request once with the
// new token. A second 401 is real and falls through as the usual provider
// error.
func doWithRetryAndAuth(
	ctx context.Context,
	http_client *http.Client,
	build_request func() (*http.Request, error),
	policy retryPolicy,
	creds CredentialSource,
) (*http.Response, error) {
	resp, err := doAttempts(ctx, http_client, build_request, policy)
	if err == nil || creds == nil || !isUnauthorized(err) {
		return resp, err
	}
	refreshed := strings.TrimSpace(creds.Token(ctx, rejectedBearer(err)))
	if refreshed == "" {
		return nil, err
	}
	return doAttempts(ctx, http_client, func() (*http.Request, error) {
		req, req_err := build_request()
		if req_err != nil {
			return nil, req_err
		}
		req.Header.Set("Authorization", "Bearer "+refreshed)
		return req, nil
	}, policy)
}

// rejectedBearer names the bare credential the provider refused, so the
// credential source can tell a stale token from one another request already
// replaced.
func rejectedBearer(err error) string {
	var http_err *HTTPError
	if !errors.As(err, &http_err) {
		return ""
	}
	credential, ok := strings.CutPrefix(http_err.authorization, "Bearer ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(credential)
}

func doAttempts(
	ctx context.Context,
	http_client *http.Client,
	build_request func() (*http.Request, error),
	policy retryPolicy,
) (*http.Response, error) {
	if http_client == nil {
		http_client = &http.Client{}
	}
	delay_ms := policy.delay_ms
	var last_err error

	for attempt := uint32(0); attempt < policy.attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := build_request()
		if err != nil {
			return nil, err
		}
		resp, err := http_client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Never include request headers or URLs with tokens in errors.
			last_err = ErrEndpointUnreachable
			if errors.Is(err, syscall.ECONNREFUSED) || attempt+1 == policy.attempts {
				return nil, last_err
			}
			wait := time.Duration(delay_ms) * time.Millisecond
			if wait_err := sleepContext(ctx, wait); wait_err != nil {
				return nil, wait_err
			}
			delay_ms = min(delay_ms*2, policy.delay_ms_max)
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		status := resp.StatusCode
		if !isRetryableStatus(status) || attempt+1 == policy.attempts {
			err := providerHTTPError(resp, req.Header.Get("Authorization"))
			_ = resp.Body.Close()
			return nil, err
		}
		retry_after := parseRetryAfter(resp.Header)
		_ = resp.Body.Close()
		wait := max(time.Duration(delay_ms)*time.Millisecond, retry_after)
		if wait_err := sleepContext(ctx, wait); wait_err != nil {
			return nil, wait_err
		}
		delay_ms = min(delay_ms*2, policy.delay_ms_max)
	}
	return nil, last_err
}

// isUnauthorized reports whether err is a 401 from the provider, which is the
// one status worth refreshing the bearer for.
func isUnauthorized(err error) bool {
	var http_err *HTTPError
	return errors.As(err, &http_err) && http_err.Status == http.StatusUnauthorized
}

// IsNotFound reports whether err is a 404 from the provider. It is exported for
// the catalog refresh, where a 404 is a fact about the endpoint rather than a
// failure: an OpenAI-compatible endpoint that publishes no /models listing —
// Vertex AI's is one — answers that way, and its model ids come from the config
// instead of from discovery.
func IsNotFound(err error) bool {
	var http_err *HTTPError
	return errors.As(err, &http_err) && http_err.Status == http.StatusNotFound
}

// HTTPError is a provider response that was not 2xx. It carries the status so
// callers can react to specific codes (a 401 triggers a credential refresh),
// and the authorization header that was refused, so the refresh names the
// bearer the provider rejected. That header stays unexported: it is a
// credential, and Error deliberately does not include it.
type HTTPError struct {
	Status        int
	Message       string
	authorization string
}

func (err *HTTPError) Error() string {
	if err.Message == "" {
		return fmt.Sprintf("provider API returned HTTP %d", err.Status)
	}
	return fmt.Sprintf("provider API returned HTTP %d: %s", err.Status, err.Message)
}

func providerHTTPError(resp *http.Response, authorization string) error {
	base := &HTTPError{Status: resp.StatusCode, authorization: authorization}
	body, err := io.ReadAll(io.LimitReader(resp.Body, http_error_bytes_max+1))
	if err != nil || int64(len(body)) > http_error_bytes_max {
		return base
	}
	var payload struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return base
	}
	message := strings.Map(func(character rune) rune {
		if unicode.IsSpace(character) {
			return ' '
		}
		if !unicode.IsGraphic(character) {
			return -1
		}
		return character
	}, payload.Error.Message)
	message = strings.Join(strings.Fields(message), " ")
	if credential, ok := strings.CutPrefix(authorization, "Bearer "); ok && credential != "" {
		message = strings.ReplaceAll(message, credential, "[REDACTED]")
	}
	base.Message = message
	return base
}

func isRetryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func parseRetryAfter(header http.Header) time.Duration {
	raw := strings.TrimSpace(header.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	seconds, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || seconds > 30 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func readSSEEvents(
	body io.Reader,
	bytes_max uint64,
	handle func(data string) error,
) error {
	limited := &io.LimitedReader{R: body, N: int64(bytes_max) + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), int(sse_event_bytes_max))

	var event_data strings.Builder
	first_line := true

	flush := func() (bool, error) {
		if event_data.Len() == 0 {
			return false, nil
		}
		payload := strings.TrimSpace(event_data.String())
		event_data.Reset()
		if payload == "" {
			return false, nil
		}
		if payload == "[DONE]" {
			return true, nil
		}
		return false, handle(payload)
	}

	for scanner.Scan() {
		line := scanner.Text()
		if first_line {
			line = strings.TrimPrefix(line, "\ufeff")
			first_line = false
		}
		if line == "" {
			done, err := flush()
			if err != nil {
				return err
			}
			if done {
				return nil
			}
			continue
		}
		field, value, ok := strings.Cut(line, ":")
		if !ok || field != "data" {
			continue
		}
		trimmed := strings.TrimPrefix(value, " ")
		if uint32(event_data.Len()+len(trimmed)+1) > sse_event_bytes_max {
			return errors.New("SSE event exceeds size limit")
		}
		event_data.WriteString(trimmed)
		event_data.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read SSE stream: %w", err)
	}
	if limited.N == 0 {
		return errors.New("SSE stream exceeded total byte limit")
	}
	_, err := flush()
	return err
}

// modelsCatalog holds the two shapes a provider's model listing comes back
// in. `{data: [{id}]}` is the OpenAI API's own answer and what every
// openai-compat provider returns. `{models: [{slug, visibility}]}` is the
// account catalog an OAuth subscription sign-in answers with: no `data` key
// at all, so a reader that only knows the first shape calls it invalid JSON.
type modelsCatalog struct {
	Data   []modelsCatalogEntry `json:"data"`
	Models []modelsCatalogEntry `json:"models"`
}

type modelsCatalogEntry struct {
	ID         string `json:"id"`
	Slug       string `json:"slug"`
	Visibility string `json:"visibility"`
}

// recognized reports whether the document was one of the known shapes. An
// absent or null list is a document we did not understand, not an empty
// catalog: the two are told apart so a wrong endpoint is not read as a
// provider that has no models.
func (catalog modelsCatalog) recognized() bool {
	return catalog.Data != nil || catalog.Models != nil
}

func listOpenAIModels(
	ctx context.Context,
	http_client *http.Client,
	base_url string,
	creds CredentialSource,
	policy retryPolicy,
) ([]string, error) {
	timeout := time.Duration(models_timeout_ms_max) * time.Millisecond
	run_ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	resp, err := doWithRetryAndAuth(run_ctx, http_client, func() (*http.Request, error) {
		req, req_err := http.NewRequestWithContext(
			run_ctx,
			http.MethodGet,
			base_url+"/models",
			nil,
		)
		if req_err != nil {
			return nil, req_err
		}
		req.Header.Set("Accept", "application/json")
		if token := creds.Token(run_ctx, ""); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return req, nil
	}, policy, creds)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(http_response_bytes_max)+1))
	if err != nil {
		return nil, fmt.Errorf("read models response: %w", err)
	}
	if uint64(len(body)) > http_response_bytes_max {
		return nil, errors.New("models response exceeds size limit")
	}

	var catalog modelsCatalog
	if err := json.Unmarshal(body, &catalog); err != nil || !catalog.recognized() {
		return nil, errors.New("invalid models catalog JSON")
	}

	entries := catalog.Data
	if entries == nil {
		entries = catalog.Models
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		// slug and visibility belong to the account catalog an OAuth
		// subscription sign-in gets back; a model it marks unlisted is not
		// one the account can select.
		id := strings.TrimSpace(strings.Clone(entry.ID))
		if id == "" {
			id = strings.TrimSpace(entry.Slug)
		}
		if id == "" || (entry.Visibility != "" && entry.Visibility != "list") {
			continue
		}
		if uint32(len(id)) <= model_id_bytes_max {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
