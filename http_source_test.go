package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fileServer serves the files (path -> content; "redirect:<url>" redirects
// there) and records the basic authentication of every request by path (""
// when none was sent)
type fileServer struct {
	*httptest.Server
	auth map[string]string
}

func newFileServer(t *testing.T, files map[string]string) *fileServer {
	t.Helper()
	f := &fileServer{auth: map[string]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		f.auth[r.URL.Path] = ""
		if ok {
			f.auth[r.URL.Path] = user + ":" + pass
		}
		content, found := files[r.URL.Path]
		if !found {
			http.NotFound(w, r)
			return
		}
		if target, ok := strings.CutPrefix(content, "redirect:"); ok {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(content))
	}))
	t.Cleanup(f.Close)
	return f
}

// httpResolver resolves http sources with a staging source on the server
func httpResolver(t *testing.T, baseURL string) *SourceResolver {
	t.Helper()
	return NewSourceResolver(t.TempDir(), t.TempDir(), false).withSources(map[string]NamedSourceSpec{
		"staging": {HTTP: &HTTPServerSpec{BaseURL: baseURL + "/c8y/", Username: "ci", Password: "s3cret"}},
	})
}

func TestHTTPSourceDownloadsWithCredentials(t *testing.T) {
	server := newFileServer(t, map[string]string{"/c8y/my-service/1.4.0/my-service-1.4.0.zip": "zip"})

	files, err := httpResolver(t, server.URL).Resolve(Source{HTTP: &HTTPSource{From: "staging", Path: "my-service/1.4.0/my-service-1.4.0.zip"}})
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "my-service-1.4.0.zip", files[0].Filename)
	assert.Empty(t, files[0].URL, "the file is uploaded, not linked")
	content, err := os.ReadFile(files[0].Path)
	require.NoError(t, err)
	assert.Equal(t, "zip", string(content))
	assert.Equal(t, "ci:s3cret", server.auth["/c8y/my-service/1.4.0/my-service-1.4.0.zip"])
}

func TestHTTPSourcePasswordFromEnv(t *testing.T) {
	server := newFileServer(t, map[string]string{"/c8y/app.zip": "zip"})
	t.Setenv("RESOURCE_PASSWORD", "from-env")
	r := httpResolver(t, server.URL)
	r.Sources["staging"].HTTP.Password = ""
	r.Sources["staging"].HTTP.PasswordFrom = &SecretRef{Env: "RESOURCE_PASSWORD"}

	_, err := r.Resolve(Source{HTTP: &HTTPSource{From: "staging", Path: "/app.zip"}})
	require.NoError(t, err)
	assert.Equal(t, "ci:from-env", server.auth["/c8y/app.zip"])
}

func TestHTTPSourceUnresolvedReferenceFails(t *testing.T) {
	server := newFileServer(t, map[string]string{"/c8y/app.zip": "zip"})
	r := httpResolver(t, server.URL)
	r.Sources["staging"].HTTP.Password = "${RESOURCE_PASSWORD}"

	_, err := r.Resolve(Source{HTTP: &HTTPSource{From: "staging", Path: "app.zip"}})
	assert.ErrorContains(t, err, "environment variable reference which is not set")
	assert.Empty(t, server.auth, "nothing is requested")
}

func TestHTTPSourceURLWithoutCredentials(t *testing.T) {
	server := newFileServer(t, map[string]string{"/files/my-plugin.zip": "zip"})

	files, err := httpResolver(t, server.URL).Resolve(Source{HTTP: &HTTPSource{URL: server.URL + "/files/my-plugin.zip", Version: "2.0.0"}})
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "2.0.0", files[0].VersionHint)
	assert.Equal(t, "2.0.0", archiveVersion(files[0]), "the version field covers filenames without a version")
	assert.Equal(t, "", server.auth["/files/my-plugin.zip"], "a plain url sends no credentials")
}

func TestHTTPSourceFilenameVersionWins(t *testing.T) {
	file := ResolvedFile{Filename: "my-service-1.4.0.zip", VersionHint: "9.9.9"}
	assert.Equal(t, "1.4.0", archiveVersion(file))
}

func TestHTTPSourceRedirects(t *testing.T) {
	other := newFileServer(t, map[string]string{"/elsewhere/app.zip": "zip"})
	server := newFileServer(t, map[string]string{
		"/c8y/same.zip":      "redirect:/c8y/moved/app.zip",
		"/c8y/moved/app.zip": "zip",
		"/c8y/cross.zip":     "redirect:" + other.URL + "/elsewhere/app.zip",
	})

	r := httpResolver(t, server.URL)
	_, err := r.Resolve(Source{HTTP: &HTTPSource{From: "staging", Path: "same.zip"}})
	require.NoError(t, err)
	assert.Equal(t, "ci:s3cret", server.auth["/c8y/moved/app.zip"], "credentials follow a redirect on the same scheme, host and port")

	_, err = r.Resolve(Source{HTTP: &HTTPSource{From: "staging", Path: "cross.zip"}})
	require.NoError(t, err)
	got, requested := other.auth["/elsewhere/app.zip"]
	require.True(t, requested)
	assert.Equal(t, "", got, "credentials are not sent to another host or port")
}

func TestHTTPSourceNotFoundIsNothingToDo(t *testing.T) {
	server := newFileServer(t, nil)

	_, err := httpResolver(t, server.URL).Resolve(Source{HTTP: &HTTPSource{From: "staging", Path: "missing.zip"}})
	require.ErrorIs(t, err, ErrNothingToDo)
	assert.ErrorContains(t, err, "404")
}

func TestHTTPSourceDryRunDoesNotDownload(t *testing.T) {
	server := newFileServer(t, map[string]string{"/c8y/app-1.0.0.zip": "zip"})
	r := httpResolver(t, server.URL)
	r.SkipDownload = true

	files, err := r.Resolve(Source{HTTP: &HTTPSource{From: "staging", Path: "app-1.0.0.zip"}})
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "app-1.0.0.zip", files[0].Filename)
	assert.NoFileExists(t, files[0].Path)
	assert.Empty(t, server.auth, "nothing is requested")
}

func TestHTTPSourceUnknownName(t *testing.T) {
	_, err := httpResolver(t, "https://example.com").Resolve(Source{HTTP: &HTTPSource{From: "prod", Path: "app.zip"}})
	assert.ErrorContains(t, err, `unknown source "prod"`)
}

func TestHTTPSourceValidation(t *testing.T) {
	for _, tc := range []struct {
		source HTTPSource
		err    string
	}{
		{HTTPSource{}, "http requires one of: from (with path), url"},
		{HTTPSource{From: "staging"}, "http.from requires a path"},
		{HTTPSource{From: "staging", Path: "a.zip", URL: "https://example.com/a.zip"}, "mutually exclusive"},
		{HTTPSource{URL: "https://example.com/", Path: "a.zip"}, "http.path requires from"},
		{HTTPSource{URL: "ftp://example.com/a.zip"}, "must be an absolute http(s) URL"},
		{HTTPSource{URL: "https://user:pass@example.com/a.zip"}, "must not contain credentials"},
		{HTTPSource{From: "staging", Path: "https://other.example.com/a.zip"}, "must be relative to the baseUrl"},
	} {
		source := Source{HTTP: &tc.source}
		assert.ErrorContains(t, source.Validate(), tc.err)
	}
	require.NoError(t, (&Source{HTTP: &HTTPSource{From: "staging", Path: "a/b-1.0.0.zip"}}).Validate())
	assert.ErrorContains(t, (&Source{Path: "./a", HTTP: &HTTPSource{URL: "https://example.com/a.zip"}}).Validate(), "mutually exclusive")
}

func TestNamedSourceValidation(t *testing.T) {
	errs := validateNamedSources(map[string]NamedSourceSpec{
		"none":     {},
		"nobase":   {HTTP: &HTTPServerSpec{}},
		"both":     {HTTP: &HTTPServerSpec{BaseURL: "https://a.example.com", Username: "u", Password: "p", PasswordFrom: &SecretRef{Env: "P"}}},
		"nouser":   {HTTP: &HTTPServerSpec{BaseURL: "https://a.example.com", PasswordFrom: &SecretRef{Env: "P"}}},
		"badenv":   {HTTP: &HTTPServerSpec{BaseURL: "https://a.example.com", Username: "u", PasswordFrom: &SecretRef{Env: "1X"}}},
		"relative": {HTTP: &HTTPServerSpec{BaseURL: "/c8y"}},
		"ok":       {HTTP: &HTTPServerSpec{BaseURL: "https://a.example.com/c8y/", Username: "u", PasswordFrom: &SecretRef{Env: "P"}}},
	})
	assert.ElementsMatch(t, []string{
		"sources.none requires http",
		"sources.nobase.http.baseUrl is required",
		"sources.both.http: password and passwordFrom are mutually exclusive",
		"sources.nouser.http: a password requires a username",
		`sources.badenv.http.passwordFrom.env: invalid environment variable name "1X"`,
		`sources.relative.http.baseUrl: must be an absolute http(s) URL, got "/c8y"`,
	}, errs)
}

func TestHTTPSourceFromIncludedFile(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"base.yaml": `
sources:
  staging:
    http:
      baseUrl: https://artifacts.example.com/c8y/
      username: ci
      passwordFrom: {env: RESOURCE_PASSWORD}
`,
		"tenant.yaml": `
include: [base.yaml]
microservices:
  - name: my-service
    source:
      http: {from: staging, path: my-service/1.4.0/my-service-1.4.0.zip}
`,
		"unknown.yaml": `
include: [base.yaml]
extensions:
  - name: my-plugin
    source:
      http: {from: production, path: my-plugin.zip}
`,
	})

	manifest, err := LoadManifest(filepath.Join(dir, "tenant.yaml"))
	require.NoError(t, err)
	require.Contains(t, manifest.Sources, "staging")
	assert.Equal(t, "staging", manifest.Microservices[0].Source.HTTP.From)

	t.Setenv("RESOURCE_PASSWORD", "from-env")
	values, err := manifest.ResolveSecretRefs(nil)
	require.NoError(t, err)
	assert.Contains(t, values, "from-env")
	assert.Equal(t, "from-env", manifest.Sources["staging"].HTTP.Password)
	assert.Contains(t, manifestSecretValues(manifest), "from-env", "the password is masked in the output")

	_, err = LoadManifest(filepath.Join(dir, "unknown.yaml"))
	assert.ErrorContains(t, err, `extensions[0]: source.http.from: unknown source "production"`)
}

func TestHTTPSourceLaterFileReplacesNamedSource(t *testing.T) {
	merged := mergeManifests(
		&Manifest{Sources: map[string]NamedSourceSpec{"staging": {HTTP: &HTTPServerSpec{BaseURL: "https://old.example.com"}}, "keep": {HTTP: &HTTPServerSpec{BaseURL: "https://keep.example.com"}}}},
		&Manifest{Sources: map[string]NamedSourceSpec{"staging": {HTTP: &HTTPServerSpec{BaseURL: "https://new.example.com"}}}},
	)
	assert.Equal(t, "https://new.example.com", merged.Sources["staging"].HTTP.BaseURL)
	assert.Equal(t, "https://keep.example.com", merged.Sources["keep"].HTTP.BaseURL)
}

func TestHTTPSourceSchema(t *testing.T) {
	schema := compileSchema(t)
	valid := `
sources:
  staging:
    http:
      baseUrl: https://artifacts.example.com/c8y/
      username: ci
      passwordFrom: {env: RESOURCE_PASSWORD}
microservices:
  - name: my-service
    source:
      http: {from: staging, path: my-service/1.4.0/my-service-1.4.0.zip}
extensions:
  - name: my-plugin
    source:
      http: {url: "https://example.com/my-plugin.zip", version: 1.0.0}
`
	assert.NoError(t, validateYAML(t, schema, []byte(valid)))
	assert.Error(t, validateYAML(t, schema, []byte("extensions:\n  - name: x\n    source:\n      path: ./x.zip\n      http: {url: 'https://example.com/x.zip'}\n")))
	assert.Error(t, validateYAML(t, schema, []byte("sources:\n  staging:\n    http: {username: ci}\n")))
}

func TestMicroserviceFromHTTPSource(t *testing.T) {
	server := newFileServer(t, map[string]string{"/c8y/my-service/1.4.0/my-service-1.4.0.zip": "zip"})
	f := newFakeC8y(t)
	f = fakeMicroserviceTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "9", "manifest": map[string]any{"version": "1.3.2"},
	}))
	s := newFakeSyncer(t, f)
	s.Resolver = httpResolver(t, server.URL)

	source := Source{HTTP: &HTTPSource{From: "staging", Path: "my-service/1.4.0/my-service-1.4.0.zip"}}
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{{Name: "my-service", Source: &source}}))
	r := firstResult(s, "my-service")

	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "version 1.3.2 -> 1.4.0 (uploaded my-service-1.4.0.zip)", r.Detail)
	assert.Len(t, f.Requests(http.MethodPost, "/application/applications/51/binaries"), 1)
	assert.Equal(t, "ci:s3cret", server.auth["/c8y/my-service/1.4.0/my-service-1.4.0.zip"])
}
