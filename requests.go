package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"resty.dev/v3"
)

// DefaultRequestRetries is how often a failed request is retried when
// neither --retries nor requests.retries is set
const DefaultRequestRetries = 3

// MaxRequestRetries is the largest accepted number of retries
const MaxRequestRetries = 10

// defaultDownloadTimeout bounds a download (with its retries) when no
// request timeout is set
const defaultDownloadTimeout = 30 * time.Minute

var (
	// retryBaseDelay is the wait before the first retry, doubled for every
	// further retry up to retryMaxDelay (shorter in tests)
	retryBaseDelay = time.Second
	retryMaxDelay  = 30 * time.Second
	// maxRetryAfter caps the wait a Retry-After header asks for
	maxRetryAfter = 2 * time.Minute
)

// RequestsSpec configures how the HTTP requests of a run are retried and
// timed out. The --retries and --timeout flags override it.
type RequestsSpec struct {
	Retries *int   `yaml:"retries" json:"retries,omitempty" jsonschema:"minimum=0,maximum=10,description=How often a failed request is retried (default 3; 0 turns retries off): downloads and idempotent platform requests (GET\\, PUT\\, DELETE) on connection errors and HTTP 408\\, 429 and 5xx responses\\, waiting as long as a Retry-After header asks. Interrupted downloads resume where they stopped when the server supports it"`
	Timeout string `yaml:"timeout" json:"timeout,omitempty" jsonschema:"description=Time limit of a single request including the transfer of its body (Go duration; default: no limit for platform requests and 30m for downloads). A request which runs out of time is retried like a failed one,example=10m"`
}

// validateRequests checks the requests section
func validateRequests(spec *RequestsSpec) []string {
	if spec == nil {
		return nil
	}
	var errs []string
	if spec.Retries != nil && (*spec.Retries < 0 || *spec.Retries > MaxRequestRetries) {
		errs = append(errs, fmt.Sprintf("requests.retries: must be between 0 and %d, got %d", MaxRequestRetries, *spec.Retries))
	}
	if timeout, err := parseOptionalDuration(spec.Timeout); err != nil {
		errs = append(errs, fmt.Sprintf("requests.timeout: %v", err))
	} else if timeout < 0 {
		errs = append(errs, "requests.timeout: must not be negative")
	}
	return errs
}

// RequestSettings are the retries and the timeout which apply to the
// requests of a run
type RequestSettings struct {
	// Retries is how often a failed request is retried (0: never)
	Retries int
	// Timeout limits each attempt of a request (0: no limit for platform
	// requests and defaultDownloadTimeout for downloads)
	Timeout time.Duration
}

// DefaultRequestSettings are the settings used when nothing is configured
func DefaultRequestSettings() RequestSettings {
	return RequestSettings{Retries: DefaultRequestRetries}
}

// resolveRequestSettings combines the requests section of the manifest
// with the flags (nil when not given), which win
func resolveRequestSettings(spec *RequestsSpec, retries *int, timeout *time.Duration) (RequestSettings, error) {
	settings := DefaultRequestSettings()
	if spec != nil {
		if spec.Retries != nil {
			settings.Retries = *spec.Retries
		}
		if spec.Timeout != "" {
			d, err := time.ParseDuration(spec.Timeout)
			if err != nil {
				return settings, fmt.Errorf("requests.timeout: %w", err)
			}
			settings.Timeout = d
		}
	}
	if retries != nil {
		settings.Retries = *retries
	}
	if timeout != nil {
		settings.Timeout = *timeout
	}
	if settings.Retries < 0 || settings.Retries > MaxRequestRetries {
		return settings, fmt.Errorf("--retries must be between 0 and %d, got %d", MaxRequestRetries, settings.Retries)
	}
	if settings.Timeout < 0 {
		return settings, fmt.Errorf("--timeout must not be negative, got %s", settings.Timeout)
	}
	return settings, nil
}

// ApplyTo configures the retries and the timeout of a Cumulocity client.
// The client retries idempotent requests on connection errors, 429 and 5xx
// responses (honoring Retry-After); 408 is added here.
func (s RequestSettings) ApplyTo(client *api.Client) {
	if client == nil {
		return
	}
	rc := client.Resty()
	rc.SetRetryCount(s.Retries)
	rc.AddRetryConditions(retryOnRequestTimeout)
	if s.Timeout > 0 {
		rc.SetTimeout(s.Timeout)
	}
}

// retryOnRequestTimeout retries requests which the server timed out (408)
func retryOnRequestTimeout(res *resty.Response, _ error) bool {
	return res != nil && res.StatusCode() == http.StatusRequestTimeout
}

// HTTPClient returns a client for downloads and other requests outside the
// platform (GitHub, Cloudsmith, file servers), which retries them
func (s RequestSettings) HTTPClient() *http.Client {
	client := &http.Client{
		Transport: &retryTransport{next: http.DefaultTransport, retries: s.Retries, timeout: s.Timeout},
	}
	if s.Timeout == 0 {
		client.Timeout = defaultDownloadTimeout
	}
	return client
}

// targetLabelKey is the context key of the label of the target a request
// is sent for
type targetLabelKey struct{}

// withTargetLabel returns a context whose requests are logged with the
// label of their target, so a log line of a target applied at the same time
// as others names its tenant
func withTargetLabel(ctx context.Context, label string) context.Context {
	if label == "" {
		return ctx
	}
	return context.WithValue(ctx, targetLabelKey{}, label)
}

// targetLogArgs returns the slog attributes which name the target of the
// context (none without a target)
func targetLogArgs(ctx context.Context) []any {
	if label, ok := ctx.Value(targetLabelKey{}).(string); ok && label != "" {
		return []any{"tenant", label}
	}
	return nil
}

// retryTransport retries idempotent requests on connection errors and on
// 408, 429 and 5xx responses (except 501), and resumes interrupted
// downloads with a Range request. timeout, when set, limits each attempt.
type retryTransport struct {
	next    http.RoundTripper
	retries int
	timeout time.Duration
}

// RoundTrip sends the request, retrying it as described on retryTransport
func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	retryable := isIdempotentMethod(req.Method) && (req.Body == nil || req.Body == http.NoBody || req.GetBody != nil)
	for attempt := 0; ; attempt++ {
		attemptReq, cancel, err := t.attemptRequest(req, attempt)
		if err != nil {
			return nil, err
		}
		resp, err := t.next.RoundTrip(attemptReq)
		if !retryable || attempt >= t.retries || req.Context().Err() != nil || !shouldRetryResponse(resp, err) {
			if err != nil {
				cancel()
				return nil, err
			}
			resp.Body = t.wrapBody(req, resp, cancel)
			return resp, nil
		}

		wait := retryDelay(attempt, resp)
		reason := ""
		if err != nil {
			reason = err.Error()
		} else {
			reason = resp.Status
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
		}
		cancel()
		args := append(targetLogArgs(req.Context()), "method", req.Method, "url", redactURL(req.URL), "reason", reason, "retry", attempt+1, "of", t.retries, "wait", wait)
		slog.Warn("Retrying request", args...)
		if err := sleepContext(req.Context(), wait); err != nil {
			return nil, err
		}
	}
}

// attemptRequest returns the request of one attempt: a fresh body for a
// retry, and the per attempt timeout
func (t *retryTransport) attemptRequest(req *http.Request, attempt int) (*http.Request, context.CancelFunc, error) {
	ctx, cancel := req.Context(), context.CancelFunc(func() {})
	if t.timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, t.timeout)
	}
	out := req.Clone(ctx)
	if attempt > 0 && req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			cancel()
			return nil, nil, err
		}
		out.Body = body
	}
	return out, cancel, nil
}

// wrapBody releases the attempt's timeout when the body is closed, and lets
// a download which breaks off resume where it stopped
func (t *retryTransport) wrapBody(req *http.Request, resp *http.Response, cancel context.CancelFunc) io.ReadCloser {
	body := &resumingBody{transport: t, req: req, body: resp.Body, cancel: cancel}
	// Resuming needs a plain GET of the whole file from a server which
	// accepts byte ranges, and the bytes as sent (not decompressed by Go)
	body.resumable = req.Method == http.MethodGet && resp.StatusCode == http.StatusOK &&
		req.Header.Get("Range") == "" && !resp.Uncompressed &&
		strings.EqualFold(strings.TrimSpace(resp.Header.Get("Accept-Ranges")), "bytes")
	// If-Range makes the server send the whole (changed) file instead of a
	// range of a different version
	if etag := resp.Header.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		body.validator = etag
	} else {
		body.validator = resp.Header.Get("Last-Modified")
	}
	return body
}

// resumingBody is the body of a response which, when reading it fails
// midway, requests the rest of the file with a Range request
type resumingBody struct {
	transport *retryTransport
	req       *http.Request
	body      io.ReadCloser
	cancel    context.CancelFunc
	resumable bool
	validator string
	read      int64
	resumes   int
}

func (b *resumingBody) Read(p []byte) (int, error) {
	for {
		n, err := b.body.Read(p)
		b.read += int64(n)
		if err == nil || errors.Is(err, io.EOF) || !b.resumable || b.resumes >= b.transport.retries || b.req.Context().Err() != nil {
			return n, err
		}
		if resumeErr := b.resume(err); resumeErr != nil {
			return n, errors.Join(err, resumeErr)
		}
		if n > 0 {
			return n, nil
		}
	}
}

// resume replaces the broken body with the rest of the file
func (b *resumingBody) resume(cause error) error {
	wait := retryDelay(b.resumes, nil)
	b.resumes++
	b.body.Close()
	b.cancel()
	slog.Warn("Resuming download", "url", redactURL(b.req.URL), "offset", b.read, "reason", cause.Error(), "retry", b.resumes, "of", b.transport.retries, "wait", wait)
	if err := sleepContext(b.req.Context(), wait); err != nil {
		return err
	}

	req, cancel, err := b.transport.attemptRequest(b.req, 0)
	if err != nil {
		return err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", b.read))
	if b.validator != "" {
		req.Header.Set("If-Range", b.validator)
	}
	resp, err := b.transport.next.RoundTrip(req)
	if err != nil {
		cancel()
		return fmt.Errorf("resume download: %w", err)
	}
	if resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", b.read)) {
		resp.Body.Close()
		cancel()
		return fmt.Errorf("resume download: the server answered the range request with %s", resp.Status)
	}
	b.body = resp.Body
	b.cancel = cancel
	return nil
}

func (b *resumingBody) Close() error {
	err := b.body.Close()
	b.cancel()
	return err
}

// isIdempotentMethod reports whether repeating a request of the method has
// the same effect as sending it once
func isIdempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// shouldRetryResponse reports whether a request failed in a way which a
// retry may fix: a connection error, a timeout, or a 408, 429 or 5xx
// response (except 501 Not Implemented). A 429 which says the rate limit is
// spent (x-ratelimit-remaining: 0) is only retried when a Retry-After
// header asks for a wait of at most maxRetryAfter, since the limit may
// reset only after an hour. A 403 is never retried, also not for a spent rate limit.
func shouldRetryResponse(resp *http.Response, err error) bool {
	if err != nil {
		return true
	}
	switch code := resp.StatusCode; {
	case code == http.StatusTooManyRequests:
		if strings.TrimSpace(resp.Header.Get("X-Ratelimit-Remaining")) != "0" {
			return true
		}
		delay, ok := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		return ok && delay <= maxRetryAfter
	case code == http.StatusRequestTimeout:
		return true
	case code == http.StatusNotImplemented:
		return false
	default:
		return code >= 500 && code <= 599
	}
}

// retryDelay returns the wait before a retry: what a Retry-After header
// asks for (capped by maxRetryAfter), otherwise a delay which doubles with
// every attempt up to retryMaxDelay
func retryDelay(attempt int, resp *http.Response) time.Duration {
	if resp != nil {
		if delay, ok := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
			return min(delay, maxRetryAfter)
		}
	}
	delay := retryBaseDelay
	for i := 0; i < attempt && delay < retryMaxDelay; i++ {
		delay *= 2
	}
	return min(delay, retryMaxDelay)
}

// parseRetryAfter parses a Retry-After header: a number of seconds or an
// HTTP date
func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			return 0, false
		}
		return time.Duration(seconds) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(at.Sub(now), 0), true
	}
	return 0, false
}

// sleepContext waits for the duration or until the context is done
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
