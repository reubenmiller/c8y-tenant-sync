package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeStoredFile serves an uploaded file: its managed object and its content
func fakeStoredFile(f *fakeC8y, id, content string) {
	f.JSON("GET /inventory/managedObjects/"+id, http.StatusOK, map[string]any{"id": id, "length": len(content)})
	f.Handle("GET /inventory/binaries/"+id, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(content))
	})
}

// fakeStoredConfiguration serves one configuration item "app" (id 700) with
// the given url. Uploads and updates are applied, so a second run sees them.
func fakeStoredConfiguration(t *testing.T, itemURL string) *fakeC8y {
	f := newFakeC8y(t)
	item := map[string]any{"id": "700", "name": "app", "type": "c8y_ConfigurationDump", "configurationType": "app.conf",
		"self": "https://t123.example.com/inventory/managedObjects/700", "url": itemURL}
	f.Handle("GET /inventory/managedObjects", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"managedObjects": []any{item}, "statistics": stats()})
	})
	f.Handle("PUT /inventory/managedObjects/700", func(w http.ResponseWriter, r *http.Request) {
		requests := f.Requests(http.MethodPut, "/inventory/managedObjects/700")
		item["url"] = requests[len(requests)-1].Body["url"]
		writeJSON(w, http.StatusOK, item)
	})
	f.Handle("POST /inventory/binaries", func(w http.ResponseWriter, r *http.Request) {
		file, _, err := r.FormFile("file")
		if !assert.NoError(t, err) {
			return
		}
		content, _ := io.ReadAll(file)
		fakeStoredFile(f, "801", string(content))
		writeJSON(w, http.StatusCreated, map[string]any{"id": "801", "self": "https://t123.example.com/inventory/binaries/801"})
	})
	f.JSON("POST /inventory/managedObjects/700/childAdditions", http.StatusCreated, map[string]any{})
	return f
}

const storedFileURL = "https://t123.example.com/inventory/binaries/800"

func syncConfigurationEntry(t *testing.T, f *fakeC8y, spec ConfigurationSpec) ChangeResult {
	t.Helper()
	s := newFakeSyncer(t, f)
	require.NoError(t, s.SyncConfiguration(context.Background(), []ConfigurationSpec{spec}))
	return resultFor(t, s, SectionConfiguration)
}

func inlineConfigurationSpec(content string) ConfigurationSpec {
	return ConfigurationSpec{Name: "app", ConfigurationType: "app.conf", Content: content}
}

func assertNoInventoryWrites(t *testing.T, f *fakeC8y) {
	t.Helper()
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		assert.Empty(t, f.Requests(method, "/inventory"), method)
	}
}

func TestConfigurationInlineContentIsCompared(t *testing.T) {
	const stored = "password=old\n"
	tests := []struct {
		name      string
		content   string
		want      Action
		downloads int
	}{
		{"same content", stored, ActionUnchanged, 1},
		{"other length", "password=other\n", ActionUpdated, 0},
		{"same length and other bytes", "password=new\n", ActionUpdated, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := fakeStoredConfiguration(t, storedFileURL)
			fakeStoredFile(f, "800", stored)

			r := syncConfigurationEntry(t, f, inlineConfigurationSpec(tt.content))
			require.NoError(t, r.Err)
			assert.Equal(t, tt.want, r.Action)
			assert.NotContains(t, r.Detail, "password")
			assert.Len(t, f.Requests(http.MethodGet, "/inventory/binaries/800"), tt.downloads, "only downloaded when the length matches")
			if tt.want == ActionUnchanged {
				assertNoInventoryWrites(t, f)
				return
			}

			uploads := f.Requests(http.MethodPost, "/inventory/binaries")
			require.Len(t, uploads, 1)
			assert.Contains(t, string(uploads[0].RawBody), tt.content)
			updates := f.Requests(http.MethodPut, "/inventory/managedObjects/700")
			require.Len(t, updates, 1)
			assert.Equal(t, "https://t123.example.com/inventory/binaries/801", updates[0].Body["url"])
			assert.Empty(t, f.Requests(http.MethodDelete, "/inventory"), "the former file is not deleted")

			// The next run finds the uploaded file
			assert.Equal(t, ActionUnchanged, syncConfigurationEntry(t, f, inlineConfigurationSpec(tt.content)).Action)
			assert.Len(t, f.Requests(http.MethodPost, "/inventory/binaries"), 1)
		})
	}
}

func TestConfigurationSourceFileIsCompared(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.conf")
	spec := ConfigurationSpec{ConfigurationType: "app.conf", Source: Source{Path: path}}
	f := fakeStoredConfiguration(t, storedFileURL)
	fakeStoredFile(f, "800", "a=1\n")

	require.NoError(t, os.WriteFile(path, []byte("a=1\n"), 0o600))
	r := syncConfigurationEntry(t, f, spec)
	require.NoError(t, r.Err)
	assert.Equal(t, ActionUnchanged, r.Action)
	assertNoInventoryWrites(t, f)

	require.NoError(t, os.WriteFile(path, []byte("a=2\n"), 0o600))
	r = syncConfigurationEntry(t, f, spec)
	require.NoError(t, r.Err)
	assert.Equal(t, ActionUpdated, r.Action)
	uploads := f.Requests(http.MethodPost, "/inventory/binaries")
	require.Len(t, uploads, 1)
	assert.Contains(t, string(uploads[0].RawBody), "a=2\n")
}

func TestConfigurationMissingFileIsUploadedAgain(t *testing.T) {
	// Neither the managed object nor the binary exists
	f := fakeStoredConfiguration(t, storedFileURL)
	assert.Equal(t, ActionUpdated, syncConfigurationEntry(t, f, inlineConfigurationSpec("a=1\n")).Action)
	assert.Len(t, f.Requests(http.MethodPost, "/inventory/binaries"), 1)

	// Only the binary is missing
	f = fakeStoredConfiguration(t, storedFileURL)
	f.JSON("GET /inventory/managedObjects/800", http.StatusOK, map[string]any{"id": "800", "length": 4})
	assert.Equal(t, ActionUpdated, syncConfigurationEntry(t, f, inlineConfigurationSpec("a=1\n")).Action)
	assert.Len(t, f.Requests(http.MethodPost, "/inventory/binaries"), 1)
}

func TestConfigurationUnreadableFileFails(t *testing.T) {
	forbidden := map[string]any{"error": "security/Forbidden", "message": "denied"}
	for route, want := range map[string]string{
		"GET /inventory/managedObjects/800": "get the uploaded file",
		"GET /inventory/binaries/800":       "download the uploaded file",
	} {
		t.Run(want, func(t *testing.T) {
			f := fakeStoredConfiguration(t, storedFileURL)
			fakeStoredFile(f, "800", "a=1\n")
			f.JSON(route, http.StatusForbidden, forbidden)

			r := syncConfigurationEntry(t, f, inlineConfigurationSpec("a=2\n"))
			assert.Equal(t, ActionFailed, r.Action)
			assert.ErrorContains(t, r.Err, want)
			assert.NotContains(t, r.Err.Error(), "a=")
			assertNoInventoryWrites(t, f)
		})
	}
}

// TestConfigurationForeignFileIsUploaded covers an item whose url points to a
// binary of another tenant: the ID can be another file in this tenant
func TestConfigurationForeignFileIsUploaded(t *testing.T) {
	f := fakeStoredConfiguration(t, "https://t999.example.com/inventory/binaries/800")
	fakeStoredFile(f, "800", "a=1\n")

	assert.Equal(t, ActionUpdated, syncConfigurationEntry(t, f, inlineConfigurationSpec("a=1\n")).Action)
	assert.Empty(t, f.Requests(http.MethodGet, "/inventory/binaries/800"))
	assert.Len(t, f.Requests(http.MethodPost, "/inventory/binaries"), 1)
}

func TestConfigurationLinkAndUploadSwitch(t *testing.T) {
	const link = "https://example.com/app.conf"
	linked := ConfigurationSpec{Name: "app", ConfigurationType: "app.conf", URL: link}

	t.Run("same link", func(t *testing.T) {
		f := fakeStoredConfiguration(t, link)
		assert.Equal(t, ActionUnchanged, syncConfigurationEntry(t, f, linked).Action)
		assertNoInventoryWrites(t, f)
	})
	for name, existing := range map[string]string{
		"other link":     "https://example.com/former.conf",
		"upload to link": storedFileURL,
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeStoredConfiguration(t, existing)
			assert.Equal(t, ActionUpdated, syncConfigurationEntry(t, f, linked).Action)
			updates := f.Requests(http.MethodPut, "/inventory/managedObjects/700")
			require.Len(t, updates, 1)
			assert.Equal(t, link, updates[0].Body["url"])
			assert.Empty(t, f.Requests(http.MethodPost, "/inventory/binaries"))
			assert.Empty(t, f.Requests(http.MethodGet, "/inventory/binaries"), "links are compared by url")
		})
	}
	t.Run("link to upload", func(t *testing.T) {
		f := fakeStoredConfiguration(t, link)
		assert.Equal(t, ActionUpdated, syncConfigurationEntry(t, f, inlineConfigurationSpec("a=1\n")).Action)
		assert.Len(t, f.Requests(http.MethodPost, "/inventory/binaries"), 1)
		assert.Empty(t, f.Requests(http.MethodGet, "/inventory/binaries"))
	})
}

func TestConfigurationReplaceUploadsSameContent(t *testing.T) {
	f := fakeStoredConfiguration(t, storedFileURL)
	fakeStoredFile(f, "800", "a=1\n")
	spec := inlineConfigurationSpec("a=1\n")
	spec.Replace = true

	assert.Equal(t, ActionUpdated, syncConfigurationEntry(t, f, spec).Action)
	assert.Equal(t, ActionUpdated, syncConfigurationEntry(t, f, spec).Action, "on every run")
	assert.Len(t, f.Requests(http.MethodPost, "/inventory/binaries"), 2)
	assert.Empty(t, f.Requests(http.MethodGet, "/inventory/binaries"), "nothing is compared")
}

func TestConfigurationDryRunDoesNotCompare(t *testing.T) {
	f := fakeStoredConfiguration(t, storedFileURL)
	s := newFakeSyncer(t, f)
	s.DryRun = true
	s.DryRunReader = f.Client()
	require.NoError(t, s.SyncConfiguration(context.Background(), []ConfigurationSpec{inlineConfigurationSpec("a=1\n")}))
	assert.Equal(t, ActionPlanned, resultFor(t, s, SectionConfiguration).Action)
	assert.Empty(t, f.Requests(http.MethodGet, "/"))
}

// TestConfigurationDebugDoesNotPrintStoredFile checks that the HTTP debug
// output neither shows the downloaded file nor consumes it
func TestConfigurationDebugDoesNotPrintStoredFile(t *testing.T) {
	f := fakeStoredConfiguration(t, storedFileURL)
	fakeStoredFile(f, "800", "password=secret\n")
	s := newFakeSyncer(t, f)
	s.Client.SetDebug(true)

	stderr := os.Stderr
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	require.NoError(t, err)
	defer file.Close()
	os.Stderr = file
	err = s.SyncConfiguration(context.Background(), []ConfigurationSpec{inlineConfigurationSpec("password=secret\n")})
	os.Stderr = stderr
	require.NoError(t, err)

	assert.Equal(t, ActionUnchanged, resultFor(t, s, SectionConfiguration).Action)
	output, err := os.ReadFile(file.Name())
	require.NoError(t, err)
	assert.Contains(t, string(output), "/inventory/binaries/800")
	assert.NotContains(t, string(output), "password=secret")
}

func TestTenantBinaryID(t *testing.T) {
	tests := []struct {
		url    string
		wantID string
	}{
		{"https://t123.example.com/inventory/binaries/42", "42"},
		{"https://T123.example.com/inventory/binaries/42", "42"},
		{"/inventory/binaries/42", "42"},
		{"https://t999.example.com/inventory/binaries/42", ""},
		{"https://example.org/file?x=/inventory/binaries/42", ""},
		{"https://t123.example.com/inventory/binaries/", ""},
		{"https://t123.example.com/other/42", ""},
		{"", ""},
	}
	for _, tt := range tests {
		id, ok := tenantBinaryID(tt.url, "session.example.com", "t123.example.com")
		assert.Equal(t, tt.wantID, id, tt.url)
		assert.Equal(t, tt.wantID != "", ok, tt.url)
	}
}

func TestSameContent(t *testing.T) {
	long := strings.Repeat("x", 64*1024)
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{"", "", true},
		{"a", "", false},
		{long, long, true},
		{long, long + "y", false},
		{long + "y", long, false},
		{long + "y", long + "z", false},
	} {
		same, err := sameContent(strings.NewReader(tt.a), bytes.NewReader([]byte(tt.b)))
		require.NoError(t, err)
		assert.Equal(t, tt.want, same)
	}
	_, err := sameContent(io.MultiReader(strings.NewReader("a"), errorReader{}), strings.NewReader("a"))
	assert.ErrorIs(t, err, io.ErrClosedPipe, "an interrupted download is an error, not a change")
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, io.ErrClosedPipe }
