package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingGitHub is a fake GitHub API which counts the requests per path.
// limited makes every request answer with a spent rate limit.
type countingGitHub struct {
	server  *httptest.Server
	mu      sync.Mutex
	counts  map[string]int
	limited bool
	reset   time.Time
	// anonymousOnly limits only the requests sent without credentials, as
	// GitHub counts them per client address apart from those with a token
	anonymousOnly bool
}

// newCountingGitHub serves the releases of acme/os (v1.0.0 and v2.0.0, each
// with a deb and an rpm asset); other repositories and tags are not found
func newCountingGitHub(t *testing.T) *countingGitHub {
	t.Helper()
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	f := &countingGitHub{counts: map[string]int{}}
	release := func(tag string) map[string]any {
		return map[string]any{
			"tag_name": tag,
			"assets": []map[string]any{
				{"name": "os_" + tag + ".deb", "browser_download_url": "https://example.com/os_" + tag + ".deb"},
				{"name": "os_" + tag + ".rpm", "browser_download_url": "https://example.com/os_" + tag + ".rpm"},
			},
		}
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.counts[r.URL.Path]++
		limited, reset := f.limited, f.reset
		if f.anonymousOnly && r.Header.Get("Authorization") != "" {
			limited = false
		}
		f.mu.Unlock()
		if limited {
			w.Header().Set("X-Ratelimit-Remaining", "0")
			if !reset.IsZero() {
				w.Header().Set("X-Ratelimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 192.0.2.1."}`))
			return
		}
		switch r.URL.Path {
		case "/repos/acme/os/releases/latest":
			_ = json.NewEncoder(w).Encode(release("v2.0.0"))
		case "/repos/acme/os/releases":
			_ = json.NewEncoder(w).Encode([]map[string]any{release("v2.0.0"), release("v1.0.0")})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

// count returns the number of requests of the path
func (f *countingGitHub) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[path]
}

// total returns the number of requests of all paths
func (f *countingGitHub) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, count := range f.counts {
		n += count
	}
	return n
}

// setLimited makes the server answer every request with a spent limit
func (f *countingGitHub) setLimited(limited bool, reset time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limited, f.reset = limited, reset
}

// githubResolver returns a resolver for the fake GitHub API without retries
func githubResolver(t *testing.T, api string) *SourceResolver {
	t.Helper()
	resolver := NewSourceResolver(t.TempDir(), t.TempDir(), false)
	resolver.HTTPClient = &http.Client{}
	resolver.GitHubAPI = api
	return resolver
}

// linkedGitHub returns a GitHub source which links its assets
func linkedGitHub(release string, assets ...string) Source {
	return Source{GitHub: &GitHubSource{Repo: "acme/os", Release: release, Assets: assets, LinkOnly: boolPtr(true)}}
}

func TestSourceCacheSameGitHubSourceSendsOneRequest(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)

	for range 2 {
		files, err := resolver.Resolve(linkedGitHub("", "*.deb"))
		require.NoError(t, err)
		require.Len(t, files, 1)
		assert.Equal(t, "os_v2.0.0.deb", files[0].Filename)
	}
	// A copy of the resolver (as the sections make) shares the cache
	probe := *resolver
	_, err := probe.Resolve(linkedGitHub("", "*.deb"))
	require.NoError(t, err)

	assert.Equal(t, 1, github.count("/repos/acme/os/releases/latest"))
	assert.Equal(t, 1, github.total())
}

func TestSourceCacheSourcesOfOneRepositoryShareTheReleaseList(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)

	debs, err := resolver.Resolve(linkedGitHub("latest-2", "*.deb"))
	require.NoError(t, err)
	rpms, err := resolver.Resolve(linkedGitHub("latest-2", "*.rpm"))
	require.NoError(t, err)

	assert.Len(t, debs, 2)
	assert.Len(t, rpms, 2)
	assert.Equal(t, "os_v2.0.0.rpm", rpms[0].Filename)
	assert.Equal(t, 1, github.count("/repos/acme/os/releases"), "the release list is read once")
}

func TestSourceCacheConcurrentResolveSendsOneRequest(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)

	var wg sync.WaitGroup
	results := make([][]ResolvedFile, 10)
	errs := make([]error, 10)
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each goroutine uses its own copy, as concurrent targets would
			copied := *resolver
			results[i], errs[i] = copied.Resolve(linkedGitHub("latest-2", "*"))
		}()
	}
	wg.Wait()

	for i := range 10 {
		require.NoError(t, errs[i])
		assert.Len(t, results[i], 4)
	}
	assert.Equal(t, 1, github.total())
}

func TestSourceCacheConcurrentDownloadsOnce(t *testing.T) {
	downloads := 0
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		downloads++
		mu.Unlock()
		_, _ = w.Write([]byte("content"))
	}))
	t.Cleanup(server.Close)
	resolver := githubResolver(t, server.URL)

	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			copied := *resolver
			_, err := copied.Fetch(ResolvedFile{URL: server.URL + "/file.zip", Filename: "file.zip"})
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.Equal(t, 1, downloads)
}

func TestSourceCacheRateLimitStopsRequestsToTheHost(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)
	reset := time.Now().Add(time.Hour)
	github.setLimited(true, reset)

	_, err := resolver.Resolve(linkedGitHub("", "*.deb"))
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrRateLimited))
	assert.Contains(t, err.Error(), "GITHUB_TOKEN")
	assert.Contains(t, err.Error(), "5,000 requests per hour")
	assert.Contains(t, err.Error(), reset.Format(time.RFC3339))
	assert.Equal(t, 1, github.total())

	// Other lookups on the host fail at once, without a request, even when
	// the server would answer again
	github.setLimited(false, time.Time{})
	_, err = resolver.Resolve(linkedGitHub("latest-2", "*.rpm"))
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrRateLimited))
	assert.Contains(t, err.Error(), "GITHUB_TOKEN")
	assert.Equal(t, 1, github.total(), "no request is sent while the limit is spent")

	// --retry-failed keeps the limit while it is in force
	resolver.ForgetFailures()
	_, err = resolver.Resolve(linkedGitHub("latest-2", "*.rpm"))
	assert.True(t, errors.Is(err, ErrRateLimited))
	assert.Equal(t, 1, github.total())
}

func TestSourceCacheRateLimitKeepsCachedResponses(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)

	_, err := resolver.Resolve(linkedGitHub("latest", "*.deb"))
	require.NoError(t, err)
	before := github.total()

	// Another repository spends the limit of the host
	github.setLimited(true, time.Now().Add(time.Hour))
	_, err = resolver.Resolve(Source{GitHub: &GitHubSource{Repo: "acme/other", LinkOnly: boolPtr(true)}})
	require.ErrorIs(t, err, ErrRateLimited)
	before++

	// A source which needs the same release reads it from the cache
	files, err := resolver.Resolve(linkedGitHub("latest", "*.rpm"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "os_v2.0.0.rpm", files[0].Filename)
	assert.Equal(t, before, github.total(), "no request is sent while the limit is spent")

	// A lookup which is not cached still fails without a request
	_, err = resolver.Resolve(linkedGitHub("latest-2", "*.rpm"))
	require.ErrorIs(t, err, ErrRateLimited)
	assert.Equal(t, before, github.total())
}

func TestSourceCacheRateLimitIsPerCredentials(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)
	github.mu.Lock()
	github.anonymousOnly = true
	github.mu.Unlock()
	github.setLimited(true, time.Now().Add(time.Hour))

	_, err := resolver.Resolve(linkedGitHub("", "*.deb"))
	require.ErrorIs(t, err, ErrRateLimited)
	assert.Contains(t, err.Error(), "GITHUB_TOKEN")

	// A source with a token counts against its own limit
	source := linkedGitHub("", "*.rpm")
	source.GitHub.Token = "secret-token"
	files, err := resolver.Resolve(source)
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, 2, github.total())

	// Requests without a token stay stopped
	_, err = resolver.Resolve(linkedGitHub("latest-2", "*.deb"))
	require.ErrorIs(t, err, ErrRateLimited)
	assert.Equal(t, 2, github.total())
}

func TestSourceCacheRateLimitReset(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	primary := now.Add(50 * time.Minute)
	header := func(remaining, retryAfter string) http.Header {
		h := http.Header{}
		h.Set("X-Ratelimit-Reset", strconv.FormatInt(primary.Unix(), 10))
		h.Set("X-Ratelimit-Remaining", remaining)
		if retryAfter != "" {
			h.Set("Retry-After", retryAfter)
		}
		return h
	}
	// A spent primary limit resets with its window
	assert.Equal(t, primary, rateLimitReset(header("0", "60"), now))
	// A secondary limit waits for Retry-After, not the primary window
	assert.Equal(t, now.Add(time.Minute), rateLimitReset(header("4000", "60"), now))
	// Without Retry-After, the primary window is all there is
	assert.Equal(t, primary, rateLimitReset(header("4000", ""), now))
	assert.True(t, rateLimitReset(http.Header{}, now).IsZero())
}

func TestSourceCacheRateLimitWithTokenHasNoHint(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)
	github.setLimited(true, time.Time{})

	source := linkedGitHub("", "*.deb")
	source.GitHub.Token = "secret-token"
	_, err := resolver.Resolve(source)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrRateLimited))
	assert.NotContains(t, err.Error(), "GITHUB_TOKEN")
	assert.NotContains(t, err.Error(), "secret-token")
	assert.Contains(t, err.Error(), "no further requests are sent to this host in this run")
}

func TestSourceCacheRateLimitEndsAtReset(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)
	// A limit which has already reset when the next lookup comes
	github.setLimited(true, time.Now().Add(-time.Second))

	_, err := resolver.Resolve(linkedGitHub("", "*.deb"))
	require.ErrorIs(t, err, ErrRateLimited)

	github.setLimited(false, time.Time{})
	resolver.ForgetFailures()
	files, err := resolver.Resolve(linkedGitHub("", "*.deb"))
	require.NoError(t, err)
	assert.Len(t, files, 1)
	assert.Equal(t, 2, github.total())
}

func TestSourceCacheFailuresAreCachedUntilForgotten(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)

	for range 2 {
		_, err := resolver.Resolve(linkedGitHub("v9.9.9"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "404")
		_, err = resolver.Resolve(linkedGitHub("", "*.deb"))
		require.NoError(t, err)
	}
	assert.Equal(t, 1, github.count("/repos/acme/os/releases/tags/v9.9.9"), "a failed lookup is not repeated")
	assert.Equal(t, 1, github.count("/repos/acme/os/releases/latest"))

	// Another source which reads the same missing release shares the
	// cached response
	_, err := resolver.Resolve(linkedGitHub("v9.9.9", "*.deb"))
	require.Error(t, err)
	assert.Equal(t, 1, github.count("/repos/acme/os/releases/tags/v9.9.9"))

	resolver.ForgetFailures()
	_, err = resolver.Resolve(linkedGitHub("v9.9.9"))
	require.Error(t, err)
	_, err = resolver.Resolve(linkedGitHub("", "*.deb"))
	require.NoError(t, err)
	assert.Equal(t, 2, github.count("/repos/acme/os/releases/tags/v9.9.9"), "a forgotten failure is sent again")
	assert.Equal(t, 1, github.count("/repos/acme/os/releases/latest"), "successful lookups stay cached")
}

func TestSourceCacheServerErrorsAreNotCached(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	resolver := githubResolver(t, server.URL)

	// The resolved source keeps its error, but another source which sends
	// the same request sends it again
	_, err := resolver.Resolve(linkedGitHub("", "*.deb"))
	require.Error(t, err)
	_, err = resolver.Resolve(linkedGitHub("", "*.rpm"))
	require.Error(t, err)
	assert.Equal(t, 2, requests)
}

func TestSourceCacheCredentialsArePartOfTheKey(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)

	_, err := resolver.Resolve(linkedGitHub("", "*.deb"))
	require.NoError(t, err)
	authenticated := linkedGitHub("", "*.deb")
	authenticated.GitHub.Token = "secret-token"
	_, err = resolver.Resolve(authenticated)
	require.NoError(t, err)
	assert.Equal(t, 2, github.total())

	resolver.cache.mu.Lock()
	defer resolver.cache.mu.Unlock()
	for key := range resolver.cache.responses {
		assert.NotContains(t, key, "secret-token")
	}
}

func TestSourceCacheResolveReturnsCopies(t *testing.T) {
	cs := tedgeReleases(t, "1.0.0")
	resolver := cloudsmithResolver(t, cs)
	source := Source{Cloudsmith: &CloudsmithSource{Repo: "thinedge/tedge-release", Packages: []string{"tedge"}, Formats: []string{"deb"}}}

	first, err := resolver.Resolve(source)
	require.NoError(t, err)
	require.Len(t, first, 1)
	first[0].Path = "/changed"
	first[0].Filename = "changed"
	first[0].Package.Version = "9.9.9"

	second, err := resolver.Resolve(source)
	require.NoError(t, err)
	require.Len(t, second, 1)
	assert.Empty(t, second[0].Path)
	assert.Equal(t, "1.0.0", second[0].Package.Version)
	assert.NotEqual(t, "changed", second[0].Filename)
}

func TestSourceCacheCloudsmithListingIsCached(t *testing.T) {
	cs := tedgeReleases(t, "1.0.0")
	resolver := cloudsmithResolver(t, cs)

	all := Source{Cloudsmith: &CloudsmithSource{Repo: "thinedge/tedge-release", Packages: []string{"tedge"}, Formats: []string{"deb"}}}
	arm := Source{Cloudsmith: &CloudsmithSource{Repo: "thinedge/tedge-release", Packages: []string{"tedge"}, Formats: []string{"deb"}, Architectures: []string{"arm64"}}}
	for range 2 {
		_, err := resolver.Resolve(all)
		require.NoError(t, err)
		_, err = resolver.Resolve(arm)
		require.NoError(t, err)
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	assert.Equal(t, 1, cs.pages, "both sources read the same listing once")
}

func TestSourceCacheHTTPSourceIsRequestedOnce(t *testing.T) {
	requests := 0
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		_, _ = w.Write([]byte("zip"))
	}))
	t.Cleanup(server.Close)
	resolver := httpResolver(t, server.URL)
	source := Source{HTTP: &HTTPSource{From: "staging", Path: "my-service/1.4.0/my-service-1.4.0.zip"}}

	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			copied := *resolver
			files, err := copied.Resolve(source)
			assert.NoError(t, err)
			assert.Len(t, files, 1)
		}()
	}
	wg.Wait()
	assert.Equal(t, 1, requests)
}

func TestSourceCacheHTTPSourceKeyIncludesTheNamedSource(t *testing.T) {
	first := newFileServer(t, map[string]string{"/c8y/app.zip": "first"})
	second := newFileServer(t, map[string]string{"/c8y/app.zip": "second"})
	resolver := httpResolver(t, first.URL)
	source := Source{HTTP: &HTTPSource{From: "staging", Path: "app.zip"}}

	a, err := resolver.Resolve(source)
	require.NoError(t, err)
	other := *resolver
	other.withSources(map[string]NamedSourceSpec{
		"staging": {HTTP: &HTTPServerSpec{BaseURL: second.URL + "/c8y/"}},
	})
	b, err := other.Resolve(source)
	require.NoError(t, err)
	assert.NotEqual(t, a[0].Path, b[0].Path, "another base URL is another source")
}

func TestSourceCacheSkipDownloadIsPartOfTheKey(t *testing.T) {
	server := newFileServer(t, map[string]string{"/c8y/app.zip": "zip"})
	resolver := httpResolver(t, server.URL)
	source := Source{HTTP: &HTTPSource{From: "staging", Path: "app.zip"}}

	probe := *resolver
	probe.SkipDownload = true
	_, err := probe.Resolve(source)
	require.NoError(t, err)
	_, statErr := server.auth["/c8y/app.zip"]
	assert.False(t, statErr, "a dry run lookup sends nothing")

	_, err = resolver.Resolve(source)
	require.NoError(t, err)
	_, sent := server.auth["/c8y/app.zip"]
	assert.True(t, sent, "the real lookup downloads the file")
}

func TestSourceCachePrefetch(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := githubResolver(t, github.server.URL)

	sources := []Source{
		linkedGitHub("", "*.deb"),
		linkedGitHub("", "*.deb"),
		linkedGitHub("latest-2", "*.rpm"),
		linkedGitHub("v9.9.9"),
		{Path: "does-not-exist"},
		{Parent: &ParentApplicationSource{}},
	}
	failures := resolver.Prefetch(context.Background(), sources, 3)
	assert.Equal(t, 3, github.total())
	require.Len(t, failures, 1, "the missing release is reported")
	assert.Equal(t, "v9.9.9", failures[0].Source.GitHub.Release)
	assert.Error(t, failures[0].Err)

	// An optional source without matching files is not a failure, as in
	// the sections
	optional := linkedGitHub("", "*.zip")
	optional.Optional = true
	assert.Empty(t, resolver.Prefetch(context.Background(), []Source{optional}, 1))
	assert.Len(t, resolver.Prefetch(context.Background(), []Source{optional, linkedGitHub("", "*.zip")}, 1), 1,
		"a source also used as required is reported")

	for _, source := range sources[:4] {
		_, _ = resolver.Resolve(source)
	}
	assert.Equal(t, 3, github.total(), "the sections only hit the cache")
}

// A source which can't be resolved is printed before the first target
func TestPrefetchSourcesReportsFailures(t *testing.T) {
	github := newCountingGitHub(t)
	var out bytes.Buffer
	s, _ := targetsSyncer(t, 2, &out)
	s.Resolver = githubResolver(t, github.server.URL)
	manifest := &Manifest{Software: []SoftwareSpec{
		{Source: linkedGitHub("", "*.deb")},
		{Source: linkedGitHub("v9.9.9")},
	}}

	s.prefetchSources(context.Background(), manifest, nil)
	assert.Contains(t, out.String(), "Source can't be resolved")
	assert.Contains(t, out.String(), "github acme/os")
	assert.Contains(t, out.String(), "v9.9.9")
	assert.Equal(t, 1, strings.Count(out.String(), "⚠️"), "only the failed source is reported")
	assert.Empty(t, s.Results, "nothing is recorded as a result")
}

func TestSourceCacheWithoutCacheStillWorks(t *testing.T) {
	github := newCountingGitHub(t)
	resolver := &SourceResolver{HTTPClient: &http.Client{}, GitHubAPI: github.server.URL}

	for range 2 {
		_, err := resolver.Resolve(linkedGitHub("", "*.deb"))
		require.NoError(t, err)
	}
	resolver.ForgetFailures()
	resolver.Prefetch(context.Background(), []Source{linkedGitHub("", "*.deb")}, 2)
	assert.Equal(t, 2, github.total())
}

func TestSourceCacheSpentRateLimitIsNotRetried(t *testing.T) {
	spent := func(code int, retryAfter string) *http.Response {
		resp := &http.Response{StatusCode: code, Header: http.Header{}}
		resp.Header.Set("X-Ratelimit-Remaining", "0")
		if retryAfter != "" {
			resp.Header.Set("Retry-After", retryAfter)
		}
		return resp
	}
	assert.False(t, shouldRetryResponse(spent(http.StatusForbidden, ""), nil))
	assert.False(t, shouldRetryResponse(spent(http.StatusForbidden, "1"), nil))
	assert.False(t, shouldRetryResponse(spent(http.StatusTooManyRequests, ""), nil))
	assert.True(t, shouldRetryResponse(spent(http.StatusTooManyRequests, "1"), nil))
	// A spent limit which resets only after the longest wait a retry makes
	// is left alone
	assert.False(t, shouldRetryResponse(spent(http.StatusTooManyRequests, "3600"), nil))
	assert.False(t, shouldRetryResponse(spent(http.StatusTooManyRequests, "not-a-delay"), nil))
	assert.True(t, shouldRetryResponse(&http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}}, nil))
}

func TestSourceCacheRateLimitDetection(t *testing.T) {
	limited := http.Header{}
	limited.Set("X-Ratelimit-Remaining", "0")
	assert.True(t, isRateLimitResponse(http.StatusForbidden, limited, nil))
	assert.True(t, isRateLimitResponse(http.StatusTooManyRequests, limited, nil))
	assert.True(t, isRateLimitResponse(http.StatusForbidden, http.Header{}, []byte(`{"message":"You have exceeded a secondary rate limit."}`)))
	assert.True(t, isRateLimitResponse(http.StatusForbidden, http.Header{}, []byte(`API rate limit exceeded for 192.0.2.1.`)))
	assert.False(t, isRateLimitResponse(http.StatusForbidden, http.Header{}, []byte(`{"message":"Resource not accessible"}`)))
	assert.False(t, isRateLimitResponse(http.StatusNotFound, limited, nil))
	assert.False(t, isRateLimitResponse(http.StatusOK, limited, nil))
}
