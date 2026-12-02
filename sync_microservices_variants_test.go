package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// variantManifest is the shipped manifest of a microservice which declares
// its context path
func variantManifest() map[string]any {
	manifest := shippedManifest()
	manifest["name"] = "my-engine"
	manifest["contextPath"] = "my-engine"
	return manifest
}

// countingServer serves one file and counts the requests for it
func countingServer(t *testing.T, path string, content []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	count := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		count.Add(1)
		_, _ = w.Write(content)
	}))
	t.Cleanup(server.Close)
	return server, count
}

func TestMicroserviceVariantsShareOneDownload(t *testing.T) {
	zip, err := os.ReadFile(manifestZip(t, "my-engine-1.1.0.zip", variantManifest()))
	require.NoError(t, err)
	server, downloads := countingServer(t, "/c8y/my-engine-1.1.0.zip", zip)

	f := fakeMicroserviceTenant(t)
	s := newFakeSyncer(t, f)
	s.Resolver = httpResolver(t, server.URL)
	source := Source{HTTP: &HTTPSource{From: "staging", Path: "my-engine-1.1.0.zip"}}
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{
		{Name: "my-engine-small", Source: &source, Manifest: &MicroserviceManifestSpec{Replicas: intPtr(1)}},
		{Name: "my-engine-large", ContextPath: "my-engine-large", Source: &source, Manifest: &MicroserviceManifestSpec{
			Resources: &ManifestResources{CPU: "2", Memory: "4Gi"},
			Replicas:  intPtr(3),
		}},
	}))

	small, large := firstResult(s, "my-engine-small"), firstResult(s, "my-engine-large")
	assert.Equal(t, ActionCreated, small.Action, small.Err)
	assert.Equal(t, "created and uploaded my-engine-1.1.0.zip with manifest overrides", small.Detail)
	assert.Equal(t, ActionCreated, large.Action, large.Err)
	assert.EqualValues(t, 1, downloads.Load(), "the zip is downloaded once per run")

	created := f.Requests(http.MethodPost, "/application/applications")
	var contextPaths []any
	for _, request := range created {
		if request.Path == "/application/applications" {
			contextPaths = append(contextPaths, request.Body["contextPath"])
		}
	}
	assert.Equal(t, []any{"my-engine-small", "my-engine-large"}, contextPaths)

	uploads := f.Requests(http.MethodPost, "/application/applications/50/binaries")
	require.Len(t, uploads, 2)
	first, second := uploadedManifest(t, uploads[0]), uploadedManifest(t, uploads[1])
	assert.EqualValues(t, 1, first["replicas"])
	assert.Equal(t, "my-engine", first["contextPath"], "a variant without contextPath keeps the shipped one")
	assert.EqualValues(t, 3, second["replicas"])
	assert.Equal(t, map[string]any{"cpu": "2", "memory": "4Gi"}, second["resources"])
	assert.Equal(t, "my-engine-large", second["contextPath"], "the contextPath of the entry replaces the shipped one")
}

func TestMicroserviceContextPathIsWrittenIntoTheUploadedManifest(t *testing.T) {
	f := fakeMicroserviceTenant(t)
	s := newFakeSyncer(t, f)
	path := manifestZip(t, "my-engine-1.1.0.zip", variantManifest())
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{{Name: "my-engine-large", ContextPath: "my-engine-large", Source: &Source{Path: path}}}))

	r := firstResult(s, "my-engine-large")
	assert.Equal(t, ActionCreated, r.Action, r.Err)
	assert.Equal(t, "created and uploaded my-engine-1.1.0.zip with context path my-engine-large", r.Detail)
	uploads := f.Requests(http.MethodPost, "/application/applications/50/binaries")
	require.Len(t, uploads, 1)
	manifest := uploadedManifest(t, uploads[0])
	assert.Equal(t, "my-engine-large", manifest["contextPath"])
	assert.Equal(t, "1.1.0", manifest["version"], "the other fields stay as shipped")
	assert.Equal(t, "MULTI_TENANT", manifest["isolation"])
}

func TestContextPathManifest(t *testing.T) {
	declared := manifestZip(t, "my-engine-1.1.0.zip", variantManifest())
	undeclared := manifestZip(t, "my-service-1.1.0.zip", shippedManifest())
	notAZip := serviceZip(t, "my-service-1.1.0.zip")
	entry := func(contextPath string) appEntry {
		return appEntry{section: SectionMicroservices, name: "my-engine-large", context: contextPath}
	}

	manifest, ok := contextPathManifest(entry("my-engine-large"), ResolvedFile{Path: declared}, nil)
	require.True(t, ok)
	assert.Equal(t, "my-engine-large", manifest["contextPath"])

	desired := variantManifest()
	manifest, ok = contextPathManifest(entry("my-engine-large"), ResolvedFile{Path: notAZip}, desired)
	require.True(t, ok, "the manifest with overrides is used when given")
	assert.Equal(t, "my-engine-large", manifest["contextPath"])

	for name, tc := range map[string]struct {
		entry appEntry
		path  string
	}{
		"no contextPath on the entry":    {entry(""), declared},
		"same as shipped":                {entry("my-engine"), declared},
		"shipped manifest declares none": {entry("my-engine-large"), undeclared},
		"zip without a manifest":         {entry("my-engine-large"), notAZip},
		"web application":                {appEntry{section: SectionApplications, context: "other"}, declared},
	} {
		t.Run(name, func(t *testing.T) {
			_, ok := contextPathManifest(tc.entry, ResolvedFile{Path: tc.path}, nil)
			assert.False(t, ok)
		})
	}
}

func TestMicroserviceVariantsNeedTheirOwnContextPath(t *testing.T) {
	for name, tc := range map[string]struct {
		manifest string
		err      string
	}{
		"variants without contextPath": {
			manifest: `microservices:
  - name: my-engine-small
    source: {path: ./my-engine-1.1.0.zip}
  - name: my-engine-large
    source: {path: ./my-engine-1.1.0.zip}
`,
			err: `microservices "my-engine-small", "my-engine-large": variants of the same source share the context path of the shipped manifest; set a different contextPath on all but one of them`,
		},
		"same explicit contextPath": {
			manifest: `microservices:
  - name: my-engine-small
    contextPath: my-engine
    source: {path: ./my-engine-1.1.0.zip}
  - name: my-engine-large
    contextPath: my-engine
    source: {path: ./my-engine-1.1.0.zip}
`,
			err: `microservices "my-engine-small" and "my-engine-large": both use contextPath "my-engine"`,
		},
		"one variant keeps the shipped contextPath": {
			manifest: `microservices:
  - name: my-engine-small
    source: {path: ./my-engine-1.1.0.zip}
  - name: my-engine-large
    contextPath: my-engine-large
    source: {path: ./my-engine-1.1.0.zip}
`,
		},
		"unsubscribed variants are not checked": {
			manifest: `microservices:
  - name: my-engine-small
    source: {path: ./my-engine-1.1.0.zip}
  - name: my-engine-large
    subscribed: false
    source: {path: ./my-engine-1.1.0.zip}
`,
		},
		"different sources": {
			manifest: `microservices:
  - name: my-engine
    source: {path: ./my-engine-1.1.0.zip}
  - name: other-service
    source: {path: ./other-service-1.0.0.zip}
`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeFile(t, t.TempDir(), "tenant.yaml", []byte(tc.manifest))
			_, err := LoadManifest(path)
			if tc.err == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tc.err)
		})
	}
}

func TestIncludedVariantsAreValidatedAfterMerging(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"base.yaml": `microservices:
  - name: my-engine-small
    source: {path: ./my-engine-1.1.0.zip}
  - name: my-engine-large
    contextPath: my-engine-large
    source: {path: ./my-engine-1.1.0.zip}
`,
	})
	path := writeFile(t, dir, "tenant.yaml", []byte(`include: [base.yaml]
microservices:
  - name: my-engine-large
    manifest: {replicas: 3}
`))
	manifest, err := LoadManifest(path)
	require.NoError(t, err)
	require.Len(t, manifest.Microservices, 2)
	assert.Equal(t, "my-engine-large", manifest.Microservices[1].ContextPath, "the contextPath of the base file is kept")
}

func TestDownloadCache(t *testing.T) {
	server, downloads := countingServer(t, "/my-engine-1.1.0.zip", []byte("zip"))
	resolver := NewSourceResolver(t.TempDir(), t.TempDir(), false)
	file := ResolvedFile{URL: server.URL + "/my-engine-1.1.0.zip", Filename: "my-engine-1.1.0.zip"}

	first, err := resolver.Fetch(file)
	require.NoError(t, err)
	second, err := resolver.Fetch(file)
	require.NoError(t, err)
	assert.Equal(t, first.Path, second.Path)
	assert.EqualValues(t, 1, downloads.Load(), "a file is downloaded once per run")

	// A file removed since (e.g. by a cleanup) is downloaded again
	require.NoError(t, os.Remove(first.Path))
	_, err = resolver.Fetch(file)
	require.NoError(t, err)
	assert.EqualValues(t, 2, downloads.Load())

	// A failed download is not remembered
	missing := ResolvedFile{URL: server.URL + "/missing.zip", Filename: "missing.zip"}
	_, err = resolver.Fetch(missing)
	assert.Error(t, err)
	_, err = resolver.Fetch(missing)
	assert.Error(t, err)

	// Without a cache, every call downloads
	var none *downloadCache
	calls := 0
	for range 2 {
		require.NoError(t, none.once("x", func() error { calls++; return nil }))
	}
	assert.Equal(t, 2, calls)
}
