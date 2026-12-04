package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrRateLimited marks a request which an API refused because its rate
// limit is spent. Once a host answered like this, no further requests with
// the same credentials are sent to it in this run (until the limit resets,
// when the reset time is known), and every new lookup on that host with
// those credentials fails with the same error. Responses read before stay
// available.
var ErrRateLimited = errors.New("rate limit exceeded")

// githubTokenHint is added to a GitHub rate limit error of a request which
// was sent without credentials
const githubTokenHint = "set GITHUB_TOKEN or GH_TOKEN (or github.token in the manifest) to raise the limit from 60 to 5,000 requests per hour"

// maxCachedResponseSize bounds the body of an API response kept in memory
const maxCachedResponseSize = 64 << 20

// sourceCache makes every external lookup of a run happen once: the API
// responses (GitHub, Cloudsmith) and the resolved sources. It is shared by
// all copies of a SourceResolver. Concurrent callers of the same lookup wait
// for the first one and get its result.
type sourceCache struct {
	mu sync.Mutex

	// responses are the API responses by method, URL and a hash of the
	// credentials sent
	responses map[string]*apiEntry

	// resolves are the results of Resolve by the canonical key of the source
	resolves map[string]*resolveEntry

	// limits are the rate limits which are spent, by host name and a hash
	// of the credentials sent (see limitKey)
	limits map[string]*rateLimitError
}

// newSourceCache returns an empty cache
func newSourceCache() *sourceCache {
	return &sourceCache{
		responses: map[string]*apiEntry{},
		resolves:  map[string]*resolveEntry{},
		limits:    map[string]*rateLimitError{},
	}
}

// apiResponse is a complete API response: its status, headers and body
type apiResponse struct {
	StatusCode int
	Status     string
	Header     http.Header
	Body       []byte
}

// apiEntry is one API request of the run. done is closed once the result
// is known.
type apiEntry struct {
	done chan struct{}
	resp *apiResponse
	err  error
}

// finished reports whether the request of the entry has completed
func (e *apiEntry) finished() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

// failed reports whether the completed entry holds a failure
func (e *apiEntry) failed() bool {
	return e.err != nil || e.resp == nil || e.resp.StatusCode != http.StatusOK
}

// resolveEntry is the result of resolving one source. done is closed once
// the result is known.
type resolveEntry struct {
	done  chan struct{}
	files []ResolvedFile
	err   error
}

// finished reports whether the resolve of the entry has completed
func (e *resolveEntry) finished() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

// rateLimitError is the error of a request refused because the rate limit
// of its host is spent
type rateLimitError struct {
	// Host is the API host whose limit is spent
	Host string
	// Status is the HTTP status of the response, e.g. 403 Forbidden
	Status string
	// Message is the start of the response body
	Message string
	// Reset is when the limit resets (zero when unknown)
	Reset time.Time
	// Hint tells how to raise the limit (empty when there is nothing to
	// suggest)
	Hint string
}

// Error describes the spent limit, when it resets and how to raise it
func (e *rateLimitError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s", ErrRateLimited.Error(), e.Host)
	if e.Status != "" || e.Message != "" {
		b.WriteString(" (")
		b.WriteString(e.Status)
		if e.Message != "" {
			if e.Status != "" {
				b.WriteString(": ")
			}
			b.WriteString(e.Message)
		}
		b.WriteString(")")
	}
	if e.Reset.IsZero() {
		b.WriteString("; no further requests are sent to this host in this run")
	} else {
		fmt.Fprintf(&b, "; the limit resets at %s, no further requests are sent to this host until then", e.Reset.Format(time.RFC3339))
	}
	if e.Hint != "" {
		b.WriteString("; ")
		b.WriteString(e.Hint)
	}
	return b.String()
}

// Is makes errors.Is(err, ErrRateLimited) match
func (e *rateLimitError) Is(target error) bool {
	return target == ErrRateLimited
}

// inForce reports whether the limit still applies at the time
func (e *rateLimitError) inForce(now time.Time) bool {
	return e.Reset.IsZero() || now.Before(e.Reset)
}

// credentialsHash returns a hash of the credentials of a request, so they
// can be part of a cache key without being stored
func credentialsHash(req *http.Request) string {
	value := req.Header.Get("Authorization")
	if value == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// apiKey returns the cache key of an API request: its method, URL and a
// hash of its credentials
func apiKey(req *http.Request) string {
	return req.Method + " " + req.URL.String() + " " + credentialsHash(req)
}

// limitKey returns the key of the rate limit a request counts against: its
// host and a hash of its credentials, since an API such as GitHub counts
// unauthenticated requests per client address and authenticated requests
// per token
func limitKey(req *http.Request) string {
	return strings.ToLower(req.URL.Host) + " " + credentialsHash(req)
}

// requestLimit returns the rate limit error of the host and credentials of
// the request while the limit is in force (nil otherwise). Without a cache,
// it is always nil.
func (c *sourceCache) requestLimit(req *http.Request) *rateLimitError {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requestLimitLocked(req)
}

// requestLimitLocked is requestLimit with the cache lock held
func (c *sourceCache) requestLimitLocked(req *http.Request) *rateLimitError {
	key := limitKey(req)
	limit := c.limits[key]
	if limit == nil {
		return nil
	}
	if !limit.inForce(time.Now()) {
		delete(c.limits, key)
		return nil
	}
	return limit
}

// setRequestLimit stops further requests to the host of the request with
// the same credentials
func (c *sourceCache) setRequestLimit(req *http.Request, limit *rateLimitError) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.limits[limitKey(req)] = limit
}

// cachedGet sends an API request once per run and returns its complete
// response. A response other than 200 is returned without an error, for
// the caller to report, except a spent rate limit which returns an error
// matching ErrRateLimited. tokenHint is added to a rate limit error of a
// request without credentials. Connection errors and responses which a
// later attempt may change (5xx, 408, 429 without a spent limit) are not
// cached. A response read earlier is returned even when the rate limit of
// the host has been spent since: the limit only stops new requests.
func (r *SourceResolver) cachedGet(req *http.Request, tokenHint string) (*apiResponse, error) {
	c := r.cache
	if c == nil {
		return r.sendAPIRequest(req, tokenHint)
	}

	key := apiKey(req)
	c.mu.Lock()
	entry, ok := c.responses[key]
	if ok && entry.finished() {
		var limit *rateLimitError
		if errors.As(entry.err, &limit) && !limit.inForce(time.Now()) {
			// The limit has reset since: ask again
			delete(c.responses, key)
			ok = false
		}
	}
	if ok {
		c.mu.Unlock()
		<-entry.done
		slog.Debug("Using the API response read earlier in this run", "url", redactURL(req.URL))
		return entry.resp, entry.err
	}
	if limit := c.requestLimitLocked(req); limit != nil {
		c.mu.Unlock()
		slog.Debug("Not sending a request to a host whose rate limit is spent", "url", redactURL(req.URL))
		return nil, limit
	}
	entry = &apiEntry{done: make(chan struct{})}
	c.responses[key] = entry
	c.mu.Unlock()

	entry.resp, entry.err = r.sendAPIRequest(req, tokenHint)
	cacheable := isCacheableAPIResult(entry.resp, entry.err)
	if !cacheable {
		c.mu.Lock()
		if c.responses[key] == entry {
			delete(c.responses, key)
		}
		c.mu.Unlock()
	}
	close(entry.done)
	return entry.resp, entry.err
}

// isCacheableAPIResult reports whether an API result stays the same for the
// rest of the run: a success, a spent rate limit, or a definite client
// error such as 404 (not 408 or 429, which a later attempt may change)
func isCacheableAPIResult(resp *apiResponse, err error) bool {
	if err != nil {
		return errors.Is(err, ErrRateLimited)
	}
	switch code := resp.StatusCode; {
	case code == http.StatusOK:
		return true
	case code == http.StatusRequestTimeout, code == http.StatusTooManyRequests:
		return false
	default:
		return code >= 400 && code < 500
	}
}

// sendAPIRequest sends an API request and reads its complete response. A
// spent rate limit stops further requests to the host and is returned as
// an error.
func (r *SourceResolver) sendAPIRequest(req *http.Request, tokenHint string) (*apiResponse, error) {
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCachedResponseSize))
	if err != nil {
		return nil, err
	}
	out := &apiResponse{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Header:     resp.Header.Clone(),
		Body:       body,
	}
	if limit := r.rateLimitOf(req, out, tokenHint); limit != nil {
		return nil, limit
	}
	return out, nil
}

// rateLimitOf returns the rate limit error of a response which says the
// limit of its host is spent (nil otherwise), and stops further requests to
// the host with the same credentials: a 403 or 429 with x-ratelimit-remaining: 0, or with a body
// which names a (secondary) rate limit
func (r *SourceResolver) rateLimitOf(req *http.Request, resp *apiResponse, tokenHint string) *rateLimitError {
	if !isRateLimitResponse(resp.StatusCode, resp.Header, resp.Body) {
		return nil
	}
	limit := &rateLimitError{
		Host:    req.URL.Host,
		Status:  resp.Status,
		Message: rateLimitMessage(resp.Body),
		Reset:   rateLimitReset(resp.Header, time.Now()),
	}
	if req.Header.Get("Authorization") == "" {
		limit.Hint = tokenHint
	}
	r.cache.setRequestLimit(req, limit)
	slog.Warn("API rate limit exceeded, no further requests are sent to the host", "host", limit.Host, "reset", limit.Reset)
	return limit
}

// isRateLimitResponse reports whether a response says the rate limit is
// spent
func isRateLimitResponse(status int, header http.Header, body []byte) bool {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return false
	}
	if strings.TrimSpace(header.Get("X-Ratelimit-Remaining")) == "0" {
		return true
	}
	text := strings.ToLower(string(body))
	return strings.Contains(text, "rate limit exceeded") || strings.Contains(text, "secondary rate limit")
}

// rateLimitReset returns when a spent limit resets (zero when unknown). The
// x-ratelimit-reset header (Unix seconds) is the end of the primary window,
// so it is used first only when x-ratelimit-remaining is 0. A secondary
// limit leaves requests remaining in the primary window and says how long
// to wait with Retry-After, which is used first otherwise.
func rateLimitReset(header http.Header, now time.Time) time.Time {
	var reset time.Time
	if value := strings.TrimSpace(header.Get("X-Ratelimit-Reset")); value != "" {
		if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds > 0 {
			reset = time.Unix(seconds, 0)
		}
	}
	if !reset.IsZero() && strings.TrimSpace(header.Get("X-Ratelimit-Remaining")) == "0" {
		return reset
	}
	if delay, ok := parseRetryAfter(header.Get("Retry-After"), now); ok {
		return now.Add(delay)
	}
	return reset
}

// rateLimitMessage returns the message of a rate limit response: the
// message field of a JSON body, or the start of the body
func rateLimitMessage(body []byte) string {
	var parsed struct {
		Message string `json:"message"`
	}
	text := strings.TrimSpace(string(body))
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.Message != "" {
		text = parsed.Message
	}
	if len(text) > 200 {
		text = text[:200] + "..."
	}
	return text
}

// resolveCacheKey is what the result of Resolve depends on: the source
// (with the named source it refers to) and the resolver settings
type resolveCacheKey struct {
	Source        Source          `json:"source"`
	Named         *HTTPServerSpec `json:"named,omitempty"`
	WorkDir       string          `json:"workDir,omitempty"`
	SkipDownload  bool            `json:"skipDownload,omitempty"`
	GitHubAPI     string          `json:"githubApi,omitempty"`
	CloudsmithAPI string          `json:"cloudsmithApi,omitempty"`
	GitHubToken   string          `json:"githubToken,omitempty"`
}

// resolveKey returns the canonical key of a source (a hash of its JSON
// encoding after named sources are expanded, so no credentials are kept),
// and false for sources which are not cached: local paths and plain URLs
// (no request is sent, and a hook may create local files during the run),
// and parent sources (read from the tenant)
func (r *SourceResolver) resolveKey(source Source) (string, bool) {
	if source.GitHub == nil && source.HTTP == nil && source.Cloudsmith == nil {
		return "", false
	}
	if source.Path != "" || source.URL != "" || source.Parent != nil {
		return "", false
	}
	key := resolveCacheKey{
		Source:        source,
		WorkDir:       r.WorkDir,
		SkipDownload:  r.SkipDownload,
		GitHubAPI:     r.GitHubAPI,
		CloudsmithAPI: r.CloudsmithAPI,
	}
	// Optional only changes how the caller treats an error
	key.Source.Optional = false
	if source.HTTP != nil && source.HTTP.From != "" {
		if named, ok := r.Sources[source.HTTP.From]; ok {
			key.Named = named.HTTP
		}
	}
	if source.GitHub != nil {
		// The token may come from the environment
		key.GitHubToken = githubToken(source.GitHub)
	}
	data, err := json.Marshal(key)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), true
}

// resolveOnce returns the result of resolve for the key, resolving it once
// per run. Errors are cached too (until ForgetFailures). The files are
// copied, so a caller which changes them does not affect other callers.
func (c *sourceCache) resolveOnce(key string, resolve func() ([]ResolvedFile, error)) ([]ResolvedFile, error) {
	c.mu.Lock()
	entry, ok := c.resolves[key]
	if !ok {
		entry = &resolveEntry{done: make(chan struct{})}
		c.resolves[key] = entry
	}
	c.mu.Unlock()

	if ok {
		<-entry.done
		slog.Debug("Using the source resolved earlier in this run")
	} else {
		entry.files, entry.err = resolve()
		close(entry.done)
	}
	return copyResolvedFiles(entry.files), entry.err
}

// copyResolvedFiles returns a deep copy of the files
func copyResolvedFiles(files []ResolvedFile) []ResolvedFile {
	if files == nil {
		return nil
	}
	out := make([]ResolvedFile, len(files))
	copy(out, files)
	for i := range out {
		if out[i].Package != nil {
			pkg := *out[i].Package
			out[i].Package = &pkg
		}
	}
	return out
}

// ForgetFailures drops the failed lookups of this run (failed resolves and
// failed API responses), so that the next attempt, such as --retry-failed,
// sends them again. Successful lookups stay cached, and so do rate limit
// failures whose limit has not reset yet (or whose reset time is unknown).
func (r *SourceResolver) ForgetFailures() {
	c := r.cache
	if c == nil {
		return
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.resolves {
		if entry.finished() && entry.err != nil {
			delete(c.resolves, key)
		}
	}
	for key, entry := range c.responses {
		if !entry.finished() || !entry.failed() {
			continue
		}
		var limit *rateLimitError
		if errors.As(entry.err, &limit) && limit.inForce(now) {
			continue
		}
		delete(c.responses, key)
	}
	for key, limit := range c.limits {
		if !limit.inForce(now) {
			delete(c.limits, key)
		}
	}
}

// PrefetchFailure is a source which Prefetch could not resolve
type PrefetchFailure struct {
	// Source is the source (one of the entries which use it)
	Source Source
	// Err is the error of the resolve, which the sections using the source
	// get too
	Err error
}

// Prefetch resolves the sources up front, each distinct source once, with
// at most concurrency sources at a time, so the sections later find them
// in the cache. The errors stay cached and are reported again by the
// sections which use the source. It returns the sources which could not be
// resolved, in the order of sources, except those only used as optional
// sources whose files are missing (ErrNothingToDo). Sources which are not
// cached (local paths, URLs and parent sources) are skipped. It returns
// when all sources are resolved or the context is done.
func (r *SourceResolver) Prefetch(ctx context.Context, sources []Source, concurrency int) []PrefetchFailure {
	if r.cache == nil {
		return nil
	}
	concurrency = max(concurrency, 1)

	index := map[string]int{}
	var distinct []Source
	// optional tells whether every entry of a distinct source is optional
	var optional []bool
	for _, source := range sources {
		key, ok := r.resolveKey(source)
		if !ok {
			continue
		}
		if i, seen := index[key]; seen {
			optional[i] = optional[i] && source.Optional
			continue
		}
		index[key] = len(distinct)
		distinct = append(distinct, source)
		optional = append(optional, source.Optional)
	}

	errs := make([]error, len(distinct))
	work := make(chan int)
	var wg sync.WaitGroup
	for range min(concurrency, len(distinct)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				_, errs[i] = r.Resolve(distinct[i])
			}
		}()
	}
	func() {
		defer close(work)
		for i := range distinct {
			select {
			case <-ctx.Done():
				return
			case work <- i:
			}
		}
	}()
	wg.Wait()

	var failures []PrefetchFailure
	for i, err := range errs {
		if err == nil || (optional[i] && errors.Is(err, ErrNothingToDo)) {
			continue
		}
		failures = append(failures, PrefetchFailure{Source: distinct[i], Err: err})
	}
	return failures
}

// sourceLabel returns a short description of a source for a message, such
// as "github acme/os"
func sourceLabel(source Source) string {
	switch {
	case source.GitHub != nil:
		return "github " + source.GitHub.Repo
	case source.Cloudsmith != nil:
		return "cloudsmith " + source.Cloudsmith.Repo
	case source.HTTP != nil && source.HTTP.From != "":
		return "http " + source.HTTP.From + ": " + source.HTTP.Path
	case source.HTTP != nil:
		return "http " + source.HTTP.URL
	case source.URL != "":
		return "url " + source.URL
	case source.Path != "":
		return "path " + source.Path
	default:
		return "source"
	}
}
