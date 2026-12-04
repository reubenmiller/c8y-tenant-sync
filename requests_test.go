package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/currenttenant"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fastRetries shortens the waits between retries for the test
func fastRetries(t *testing.T) {
	t.Helper()
	base, maxDelay := retryBaseDelay, retryMaxDelay
	retryBaseDelay, retryMaxDelay = time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { retryBaseDelay, retryMaxDelay = base, maxDelay })
}

// failingServer answers the first failures requests with the status, then
// with the body
func failingServer(t *testing.T, failures int, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if int(calls.Add(1)) <= failures {
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func TestRetryTransportRetriesServerErrors(t *testing.T) {
	fastRetries(t)
	for _, status := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			server, calls := failingServer(t, 2, status, "ok")
			resp, err := RequestSettings{Retries: 3}.HTTPClient().Get(server.URL)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, "ok", string(body))
			assert.Equal(t, int32(3), calls.Load())
		})
	}
}

func TestRetryTransportGivesUp(t *testing.T) {
	fastRetries(t)
	server, calls := failingServer(t, 10, http.StatusBadGateway, "ok")
	resp, err := RequestSettings{Retries: 2}.HTTPClient().Get(server.URL)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusBadGateway, resp.StatusCode, "the last response is returned")
	assert.Equal(t, int32(3), calls.Load(), "the first attempt and 2 retries")
}

func TestRetryTransportNoRetries(t *testing.T) {
	fastRetries(t)
	server, calls := failingServer(t, 1, http.StatusServiceUnavailable, "ok")
	resp, err := RequestSettings{Retries: 0}.HTTPClient().Get(server.URL)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, int32(1), calls.Load())
}

func TestRetryTransportDoesNotRetryClientErrors(t *testing.T) {
	fastRetries(t)
	for _, status := range []int{http.StatusNotFound, http.StatusUnauthorized, http.StatusNotImplemented} {
		server, calls := failingServer(t, 1, status, "ok")
		resp, err := RequestSettings{Retries: 3}.HTTPClient().Get(server.URL)
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, status, resp.StatusCode)
		assert.Equal(t, int32(1), calls.Load(), "status %d", status)
	}
}

func TestRetryTransportDoesNotRetryPost(t *testing.T) {
	fastRetries(t)
	server, calls := failingServer(t, 1, http.StatusServiceUnavailable, "ok")
	resp, err := RequestSettings{Retries: 3}.HTTPClient().Post(server.URL, "text/plain", strings.NewReader("data"))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, int32(1), calls.Load(), "POST is not idempotent")
}

func TestRetryTransportResendsPutBody(t *testing.T) {
	fastRetries(t)
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		if len(bodies) == 1 {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	t.Cleanup(server.Close)

	req, err := http.NewRequest(http.MethodPut, server.URL, strings.NewReader("data"))
	require.NoError(t, err)
	resp, err := RequestSettings{Retries: 1}.HTTPClient().Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, []string{"data", "data"}, bodies)
}

func TestRetryTransportRetriesConnectionErrors(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			// Drop the connection without an answer
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(server.Close)

	resp, err := RequestSettings{Retries: 1}.HTTPClient().Get(server.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, "ok", string(body))
	assert.Equal(t, int32(2), calls.Load())
}

func TestRetryTransportTimeoutPerAttempt(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			// The first attempt stalls
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(server.Close)

	client := RequestSettings{Retries: 1, Timeout: 200 * time.Millisecond}.HTTPClient()
	assert.Zero(t, client.Timeout, "the timeout applies per attempt")
	resp, err := client.Get(server.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, "ok", string(body))
	assert.Equal(t, int32(2), calls.Load())

	assert.Equal(t, defaultDownloadTimeout, RequestSettings{}.HTTPClient().Timeout, "downloads are limited without a timeout")
}

func TestRetryTransportHonorsRetryAfter(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	var times []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		times = append(times, time.Now())
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(server.Close)

	resp, err := RequestSettings{Retries: 1}.HTTPClient().Get(server.URL)
	require.NoError(t, err)
	resp.Body.Close()
	require.Len(t, times, 2)
	assert.GreaterOrEqual(t, times[1].Sub(times[0]), 900*time.Millisecond, "the retry waits as asked")
}

func TestRetryTransportLogsTheTarget(t *testing.T) {
	fastRetries(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	server, _ := failingServer(t, 1, http.StatusServiceUnavailable, "ok")

	ctx := withTargetLabel(context.Background(), "t100")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	resp, err := RequestSettings{Retries: 1}.HTTPClient().Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Contains(t, logs.String(), "Retrying request")
	assert.Contains(t, logs.String(), "tenant=t100")
	assert.Empty(t, targetLogArgs(context.Background()))
}

func TestRetryTransportStopsWhenCancelled(t *testing.T) {
	retryBaseDelay, retryMaxDelay = time.Hour, time.Hour
	t.Cleanup(func() { retryBaseDelay, retryMaxDelay = time.Second, 30*time.Second })
	server, _ := failingServer(t, 10, http.StatusServiceUnavailable, "ok")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	_, err := RequestSettings{Retries: 3}.HTTPClient().Do(req)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

// rangeServer serves content, and breaks off the first full response after
// half of it (unless ranges are not supported, then every time)
func rangeServer(t *testing.T, content string, acceptRanges bool) (*httptest.Server, *[]string) {
	t.Helper()
	var ranges []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		if acceptRanges {
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("ETag", `"v1"`)
		}
		if rng := r.Header.Get("Range"); rng != "" && acceptRanges {
			assert.Equal(t, `"v1"`, r.Header.Get("If-Range"))
			start, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-"))
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(len(content)-1)+"/"+strconv.Itoa(len(content)))
			w.Header().Set("Content-Length", strconv.Itoa(len(content)-start))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte(content[start:]))
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		_, _ = w.Write([]byte(content[:len(content)/2]))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(server.Close)
	return server, &ranges
}

func TestRetryTransportResumesDownloads(t *testing.T) {
	fastRetries(t)
	content := strings.Repeat("0123456789", 1000)
	server, ranges := rangeServer(t, content, true)

	resp, err := RequestSettings{Retries: 2}.HTTPClient().Get(server.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, content, string(body))
	assert.Equal(t, []string{"", "bytes=5000-"}, *ranges)
}

func TestRetryTransportDownloadWithoutRanges(t *testing.T) {
	fastRetries(t)
	server, ranges := rangeServer(t, strings.Repeat("x", 1000), false)

	resp, err := RequestSettings{Retries: 2}.HTTPClient().Get(server.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	require.Error(t, err, "the download cannot resume")
	assert.Len(t, *ranges, 1)
}

func TestHTTPSourceDownloadRetries(t *testing.T) {
	fastRetries(t)
	server, calls := failingServer(t, 1, http.StatusBadGateway, "zip")

	resolver := NewSourceResolver(t.TempDir(), t.TempDir(), false).withRequests(RequestSettings{Retries: 1})
	files, err := resolver.Resolve(Source{HTTP: &HTTPSource{URL: server.URL + "/my-service-1.0.0.zip"}})
	require.NoError(t, err)
	require.Len(t, files, 1)
	content, err := os.ReadFile(files[0].Path)
	require.NoError(t, err)
	assert.Equal(t, "zip", string(content))
	assert.Equal(t, int32(2), calls.Load())
}

func TestRequestSettingsApplyToClient(t *testing.T) {
	for _, tc := range []struct {
		status int
		ok     bool
	}{
		{http.StatusRequestTimeout, true},
		{http.StatusServiceUnavailable, true},
		{http.StatusBadRequest, false},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			f := newFakeC8y(t)
			var calls atomic.Int32
			f.Handle("GET /tenant/currentTenant", func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					writeJSON(w, tc.status, map[string]any{"error": "test/failed", "message": "failed"})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"name": "t123"})
			})
			client := f.Client()
			RequestSettings{Retries: 1, Timeout: time.Minute}.ApplyTo(client)
			client.Resty().SetRetryWaitTime(time.Millisecond).SetRetryMaxWaitTime(time.Millisecond)
			assert.Equal(t, time.Minute, client.Resty().Timeout())

			result := client.Tenants.Current.Get(context.Background(), currenttenant.GetOptions{})
			if tc.ok {
				require.NoError(t, result.Err)
				assert.Equal(t, int32(2), calls.Load())
			} else {
				require.Error(t, result.Err)
				assert.Equal(t, int32(1), calls.Load())
			}
		})
	}

	f := newFakeC8y(t)
	var calls atomic.Int32
	f.Handle("GET /tenant/currentTenant", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "test/failed", "message": "failed"})
	})
	client := f.Client()
	RequestSettings{Retries: 0}.ApplyTo(client)
	result := client.Tenants.Current.Get(context.Background(), currenttenant.GetOptions{})
	require.Error(t, result.Err)
	assert.Equal(t, int32(1), calls.Load(), "retries: 0 turns retries off")
}

func TestResolveRequestSettings(t *testing.T) {
	settings, err := resolveRequestSettings(nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, RequestSettings{Retries: DefaultRequestRetries}, settings)

	five, zero := 5, 0
	settings, err = resolveRequestSettings(&RequestsSpec{Retries: &five, Timeout: "2m"}, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, RequestSettings{Retries: 5, Timeout: 2 * time.Minute}, settings)

	// The flags win, also when they turn retries off
	timeout := 30 * time.Second
	settings, err = resolveRequestSettings(&RequestsSpec{Retries: &five, Timeout: "2m"}, &zero, &timeout)
	require.NoError(t, err)
	assert.Equal(t, RequestSettings{Retries: 0, Timeout: 30 * time.Second}, settings)

	tooMany := 11
	_, err = resolveRequestSettings(nil, &tooMany, nil)
	assert.ErrorContains(t, err, "--retries must be between 0 and 10")
	negative := -time.Second
	_, err = resolveRequestSettings(nil, nil, &negative)
	assert.ErrorContains(t, err, "--timeout must not be negative")
}

func TestManifestRequestsValidation(t *testing.T) {
	manifest, err := LoadManifest(writeManifest(t, "requests:\n  retries: 5\n  timeout: 10m\n"))
	require.NoError(t, err)
	require.NotNil(t, manifest.Requests)
	assert.Equal(t, 5, *manifest.Requests.Retries)
	assert.Equal(t, "10m", manifest.Requests.Timeout)

	_, err = LoadManifest(writeManifest(t, "requests:\n  retries: 11\n"))
	assert.ErrorContains(t, err, "requests.retries: must be between 0 and 10")
	_, err = LoadManifest(writeManifest(t, "requests:\n  timeout: soon\n"))
	assert.ErrorContains(t, err, "requests.timeout")
	_, err = LoadManifest(writeManifest(t, "requests:\n  timeout: -1m\n"))
	assert.ErrorContains(t, err, "requests.timeout: must not be negative")
}

func TestMergeManifestsRequests(t *testing.T) {
	one, two := 1, 2
	base := &Manifest{Requests: &RequestsSpec{Retries: &one, Timeout: "1m"}}

	merged := mergeManifests(base, &Manifest{})
	assert.Equal(t, base.Requests, merged.Requests, "kept when the later file has none")

	over := &RequestsSpec{Retries: &two}
	merged = mergeManifests(base, &Manifest{Requests: over})
	assert.Equal(t, over, merged.Requests, "the later file replaces the section")
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	d, ok := parseRetryAfter("3", now)
	assert.True(t, ok)
	assert.Equal(t, 3*time.Second, d)

	d, ok = parseRetryAfter(now.Add(10*time.Second).Format(http.TimeFormat), now)
	assert.True(t, ok)
	assert.Equal(t, 10*time.Second, d)

	d, ok = parseRetryAfter(now.Add(-time.Minute).Format(http.TimeFormat), now)
	assert.True(t, ok)
	assert.Zero(t, d, "a date in the past means now")

	for _, value := range []string{"", "-1", "later"} {
		_, ok = parseRetryAfter(value, now)
		assert.False(t, ok, value)
	}
}

func TestRetryDelay(t *testing.T) {
	assert.Equal(t, time.Second, retryDelay(0, nil))
	assert.Equal(t, 2*time.Second, retryDelay(1, nil))
	assert.Equal(t, 8*time.Second, retryDelay(3, nil))
	assert.Equal(t, 30*time.Second, retryDelay(9, nil), "capped")

	resp := &http.Response{Header: http.Header{"Retry-After": []string{"3600"}}}
	assert.Equal(t, maxRetryAfter, retryDelay(0, resp), "Retry-After is capped")
}
