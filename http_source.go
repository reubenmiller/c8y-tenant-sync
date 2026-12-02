package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// NamedSourceSpec is a reusable source declared once under sources and
// referenced by name from the entries (source.http.from), so credentials are
// not repeated in every entry
type NamedSourceSpec struct {
	// HTTP is a file server such as Artifactory, Nexus or a staging server
	HTTP *HTTPServerSpec `yaml:"http" json:"http" jsonschema:"description=A file server (e.g. Artifactory or Nexus or a staging server) which entries download from with source.http.from"`
}

// HTTPServerSpec is the base URL and the credentials of a file server
type HTTPServerSpec struct {
	// BaseURL is the URL the paths of the entries are relative to
	BaseURL string `yaml:"baseUrl" json:"baseUrl" jsonschema:"description=The http(s) URL which the source.http.path of the entries is relative to,example=https://artifacts.example.com/c8y/"`

	// Username for basic authentication
	Username string `yaml:"username" json:"username,omitempty" jsonschema:"description=Username for basic authentication (supports ${VAR} expansion)"`

	// Password for basic authentication. Inject it with ${VAR} expansion or
	// use PasswordFrom.
	Password string `yaml:"password" json:"password,omitempty" jsonschema:"description=Password for basic authentication (supports ${VAR} expansion); mutually exclusive with passwordFrom"`

	// PasswordFrom takes the password from an environment variable or a
	// generated value
	PasswordFrom *SecretRef `yaml:"passwordFrom" json:"passwordFrom,omitempty" jsonschema:"description=Take the password for basic authentication from an environment variable (env) or a generated value (generate); mutually exclusive with password"`
}

// HasCredentials reports whether the server sends credentials
func (s *HTTPServerSpec) HasCredentials() bool {
	return s != nil && (s.Username != "" || s.Password != "" || s.PasswordFrom != nil)
}

// password returns the password, reading an env reference which was not
// resolved yet (e.g. by validate)
func (s *HTTPServerSpec) password() (string, error) {
	if s.Password != "" || s.PasswordFrom == nil {
		return s.Password, nil
	}
	return s.PasswordFrom.resolve(nil)
}

// validate checks a named http source
func (s *HTTPServerSpec) validate(label string) []string {
	var errs []string
	if s.BaseURL == "" {
		errs = append(errs, label+".baseUrl is required")
	} else if err := validateHTTPURL(s.BaseURL); err != nil {
		errs = append(errs, fmt.Sprintf("%s.baseUrl: %v", label, err))
	}
	if s.Password != "" && s.PasswordFrom != nil {
		errs = append(errs, label+": password and passwordFrom are mutually exclusive")
	}
	if s.PasswordFrom != nil {
		errs = append(errs, s.PasswordFrom.validate(label+".passwordFrom")...)
	}
	if s.Username == "" && (s.Password != "" || s.PasswordFrom != nil) {
		errs = append(errs, label+": a password requires a username")
	}
	return errs
}

// HTTPSource downloads a single file from an http(s) server: a path on a
// named source (with its credentials) or a URL
type HTTPSource struct {
	// From is the name of a source under sources
	From string `yaml:"from" json:"from,omitempty" jsonschema:"description=Name of a source declared under sources whose base URL and credentials are used; requires path"`

	// Path is the file path relative to the base URL of From
	Path string `yaml:"path" json:"path,omitempty" jsonschema:"description=Path of the file relative to the baseUrl of the named source,example=my-service/1.4.0/my-service-1.4.0.zip"`

	// URL is the full URL of a file which needs no credentials
	URL string `yaml:"url" json:"url,omitempty" jsonschema:"description=Full http(s) URL of the file (no credentials are sent); mutually exclusive with from"`

	// Version is used when the filename has no version
	Version string `yaml:"version" json:"version,omitempty" jsonschema:"description=Version of the file when its filename has none (the version in the filename takes precedence)"`
}

func (h *HTTPSource) validate() error {
	switch {
	case h.From == "" && h.URL == "":
		return fmt.Errorf("http requires one of: from (with path), url")
	case h.From != "" && h.URL != "":
		return fmt.Errorf("http.from and http.url are mutually exclusive")
	case h.From != "" && h.Path == "":
		return fmt.Errorf("http.from requires a path")
	case h.URL != "" && h.Path != "":
		return fmt.Errorf("http.path requires from (http.url is the full URL)")
	case h.URL != "":
		if err := validateHTTPURL(h.URL); err != nil {
			return fmt.Errorf("http.url: %w", err)
		}
	}
	if h.Path != "" {
		if parsed, err := url.Parse(h.Path); err != nil || parsed.Scheme != "" || parsed.Host != "" {
			return fmt.Errorf("http.path must be relative to the baseUrl of the source, got %q", h.Path)
		}
	}
	return nil
}

// validateHTTPURL checks that the value is an absolute http(s) URL
func validateHTTPURL(value string) error {
	parsed, err := url.Parse(value)
	if err != nil {
		return err
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("must be an absolute http(s) URL, got %q", value)
	}
	if parsed.User != nil {
		return fmt.Errorf("must not contain credentials (use username and passwordFrom of a named source)")
	}
	return nil
}

// validateNamedSources checks the sources section of one manifest file
func validateNamedSources(sources map[string]NamedSourceSpec) []string {
	var errs []string
	for _, name := range sortedSourceNames(sources) {
		label := "sources." + name
		if strings.TrimSpace(name) == "" {
			errs = append(errs, "sources: a source name must not be empty")
			continue
		}
		if sources[name].HTTP == nil {
			errs = append(errs, label+" requires http")
			continue
		}
		errs = append(errs, sources[name].HTTP.validate(label+".http")...)
	}
	return errs
}

// validateSourceRefs checks that every source.http.from names a source
// under sources. It runs on the merged manifest, since the named source can
// be declared in another file than the entry which uses it.
func (m *Manifest) validateSourceRefs() error {
	var errs []string
	m.forEachSource(func(label string, source *Source) {
		if source.HTTP == nil || source.HTTP.From == "" {
			return
		}
		if named, ok := m.Sources[source.HTTP.From]; !ok || named.HTTP == nil {
			errs = append(errs, fmt.Sprintf("%s: source.http.from: unknown source %q (declare it under sources)", label, source.HTTP.From))
		}
	})
	if len(errs) > 0 {
		return fmt.Errorf("invalid manifest:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return nil
}

// sortedSourceNames returns the names of the sources in order
func sortedSourceNames(values map[string]NamedSourceSpec) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// mergeNamedSources returns the sources of base and over, where a source of
// over replaces the source of base with the same name
func mergeNamedSources(base, over map[string]NamedSourceSpec) map[string]NamedSourceSpec {
	if len(base)+len(over) == 0 {
		return nil
	}
	out := make(map[string]NamedSourceSpec, len(base)+len(over))
	for name, source := range base {
		out[name] = source
	}
	for name, source := range over {
		out[name] = source
	}
	return out
}

// withSources sets the named sources which http sources refer to
func (r *SourceResolver) withSources(sources map[string]NamedSourceSpec) *SourceResolver {
	r.Sources = sources
	return r
}

// httpTarget returns the URL of an http source and the server whose
// credentials are sent (nil for a plain URL)
func (r *SourceResolver) httpTarget(source *HTTPSource) (string, *HTTPServerSpec, error) {
	if source.From == "" {
		return source.URL, nil, nil
	}
	named, ok := r.Sources[source.From]
	if !ok || named.HTTP == nil {
		return "", nil, fmt.Errorf("unknown source %q (declare it under sources)", source.From)
	}
	base := strings.TrimSuffix(named.HTTP.BaseURL, "/")
	return base + "/" + strings.TrimPrefix(source.Path, "/"), named.HTTP, nil
}

// resolveHTTP downloads the file of an http source to the work directory
// (or only names it in a dry run)
func (r *SourceResolver) resolveHTTP(source *HTTPSource) ([]ResolvedFile, error) {
	target, server, err := r.httpTarget(source)
	if err != nil {
		return nil, err
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	name := path.Base(parsed.Path)
	if name == "" || name == "." || name == "/" {
		return nil, fmt.Errorf("the URL %s has no filename", redactURL(parsed))
	}
	// Files with the same name from different URLs must not overwrite each
	// other
	sum := sha256.Sum256([]byte(target))
	dir := filepath.Join(r.WorkDir, "http", hex.EncodeToString(sum[:])[:12])
	file := ResolvedFile{
		Path:        filepath.Join(dir, name),
		Filename:    name,
		VersionHint: source.Version,
	}
	if r.SkipDownload {
		// Dry-run: name the file without downloading it
		return []ResolvedFile{file}, nil
	}
	if err := r.downloadHTTP(parsed, server, dir, file.Path); err != nil {
		return nil, fmt.Errorf("failed to download %s: %w", redactURL(parsed), err)
	}
	return []ResolvedFile{file}, nil
}

// redactURL returns the URL without a query, which could hold a token
func redactURL(u *url.URL) string {
	clean := *u
	clean.RawQuery = ""
	clean.User = nil
	return clean.String()
}

// sameOrigin reports whether two URLs have the same scheme, host and port
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host) && a.Port() == b.Port()
}

// maxRedirects is the number of redirects a download follows (as Go's
// default client)
const maxRedirects = 10

// downloadHTTP downloads a file with basic authentication, once per run.
// The credentials are only sent while the redirects stay on the scheme, host
// and port of the first URL: once a redirect leaves it, they are not sent
// again.
func (r *SourceResolver) downloadHTTP(target *url.URL, server *HTTPServerSpec, dir, dest string) error {
	return r.downloads.once(dest, func() error {
		return r.downloadHTTPTo(target, server, dir, dest)
	})
}

// downloadHTTPTo downloads the file of an http source (see downloadHTTP)
func (r *SourceResolver) downloadHTTPTo(target *url.URL, server *HTTPServerSpec, dir, dest string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	if server.HasCredentials() {
		password, err := server.password()
		if err != nil {
			return fmt.Errorf("password: %w", err)
		}
		// expandEnv leaves unknown ${VAR} references in place
		if strings.Contains(server.Username, "${") || strings.Contains(password, "${") {
			return fmt.Errorf("the username or password holds an environment variable reference which is not set")
		}
		req.SetBasicAuth(server.Username, password)
	}

	client := &http.Client{}
	if r.HTTPClient != nil {
		*client = *r.HTTPClient
	}
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		for _, hop := range append(via, next) {
			if !sameOrigin(hop.URL, target) {
				next.Header.Del("Authorization")
				break
			}
		}
		return nil
	}

	slog.Info("Downloading file", "url", redactURL(target))
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("download returned %s: %w", resp.Status, ErrNothingToDo)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned %s", resp.Status)
	}

	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		out.Close()
		os.Remove(dest)
		return err
	}
	if err := out.Close(); err != nil {
		return errors.Join(err, os.Remove(dest))
	}
	return nil
}
