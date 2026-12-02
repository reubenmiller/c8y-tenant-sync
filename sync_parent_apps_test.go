package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const parentArchive = "PK parent devicemanagement"

// fakeParentTenant is fakeHostedTenant which can also clone the built-in
// devicemanagement application (version 1025.14.0, active binary 500) into
// the temporary application 77, serve the binary of the clone and delete it
func fakeParentTenant(t *testing.T, apps ...map[string]any) *fakeC8y {
	f := fakeHostedTenant(t, apps...)
	f.JSON("POST /application/applications/1/clone", http.StatusCreated, map[string]any{
		"id": "77", "name": "clonedevicemanagement", "type": "HOSTED",
		"contextPath":     "clonedevicemanagement",
		"activeVersionId": "770",
		"owner":           map[string]any{"tenant": map[string]any{"id": "t123"}},
	})
	f.Handle("GET /application/applications/77/binaries/770", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte(parentArchive))
	})
	f.Handle("DELETE /application/applications/77", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	return f
}

func parentSpec() ApplicationSpec {
	return ApplicationSpec{
		Name:   "devicemanagement",
		Source: &Source{Parent: &ParentApplicationSource{}},
	}
}

func TestParentSourceCreatesCopyOfParentApplication(t *testing.T) {
	f := fakeParentTenant(t)
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{parentSpec()}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionCreated, r.Action, r.Detail)
	assert.Contains(t, r.Detail, "tenant-owned copy")
	assert.Contains(t, r.Detail, "devicemanagement-1025.14.0.zip")
	assert.Contains(t, r.Detail, "copied from the application of tenant management")

	assert.Len(t, exactRequests(f, http.MethodPost, "/application/applications/1/clone"), 1)
	assert.Len(t, exactRequests(f, http.MethodGet, "/application/applications/77/binaries/770"), 1)
	assert.Len(t, exactRequests(f, http.MethodDelete, "/application/applications/77"), 1, "the temporary clone is deleted")

	created := exactRequests(f, http.MethodPost, "/application/applications")
	require.Len(t, created, 1)
	assert.Equal(t, "devicemanagement", created[0].Body["contextPath"])
	uploads := f.Requests(http.MethodPost, "/application/applications/99/binaries")
	require.Len(t, uploads, 1)
	assert.Contains(t, string(uploads[0].RawBody), parentArchive, "the binary of the clone is uploaded")
	assert.Contains(t, string(uploads[0].RawBody), "devicemanagement-1025.14.0.zip")
	descriptions := putsWith(f, "99", "description")
	require.Len(t, descriptions, 1)
	assert.Equal(t, builtinDescription, descriptions[0].Body["description"])
}

func TestParentSourceAtParentVersionIsUnchanged(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeParentTenant(t, ownDeviceManagement(f.server.URL, "1025.14.0"))
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{parentSpec()}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionUnchanged, r.Action, r.Detail)
	assert.Equal(t, "version 1025.14.0 already active", r.Detail)
	assert.Empty(t, f.Requests(http.MethodPost, "/application/applications/1/clone"), "nothing is cloned when the version is active")
	assert.Empty(t, f.Requests(http.MethodPost, "/application/applications/42/binaries"))
}

func TestParentSourceUploadsNewParentVersion(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeParentTenant(t, ownDeviceManagement(f.server.URL, "1025.12.0"))
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{parentSpec()}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionUpdated, r.Action, r.Detail)
	assert.Equal(t, "version 1025.12.0 -> 1025.14.0 (uploaded devicemanagement-1025.14.0.zip); copied from the application of tenant management", r.Detail)
	assert.Empty(t, exactRequests(f, http.MethodPost, "/application/applications"), "the existing copy is reused")
	uploads := f.Requests(http.MethodPost, "/application/applications/42/binaries")
	require.Len(t, uploads, 1)
	assert.Contains(t, string(uploads[0].RawBody), parentArchive)
	assert.Len(t, exactRequests(f, http.MethodDelete, "/application/applications/77"), 1)
}

func TestParentSourceReportsLeftoverClone(t *testing.T) {
	f := fakeParentTenant(t)
	f.JSON("DELETE /application/applications/77", http.StatusForbidden, map[string]any{"message": "denied"})
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{parentSpec()}))

	var cleanup *ChangeResult
	for i, r := range s.Results {
		if r.Item == "devicemanagement" && r.Action == ActionFailed {
			cleanup = &s.Results[i]
		}
	}
	require.NotNil(t, cleanup, "results: %+v", s.Results)
	assert.Contains(t, cleanup.Err.Error(), `delete the temporary clone "clonedevicemanagement" (id 77)`)
	assert.Equal(t, ActionCreated, firstResult(s, "devicemanagement").Action, "the copy is still deployed")
}

func TestParentSourceCloneConflictHint(t *testing.T) {
	f := fakeParentTenant(t)
	f.JSON("POST /application/applications/1/clone", http.StatusConflict, map[string]any{"message": "duplicate key"})
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{parentSpec()}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionFailed, r.Action)
	assert.Contains(t, r.Err.Error(), "duplicate key")
	assert.Contains(t, r.Err.Error(), `starts with "clone"`)
	assert.Empty(t, exactRequests(f, http.MethodPost, "/application/applications"), "nothing is created without the binary")
}

func TestParentSourceWithoutParentApplication(t *testing.T) {
	f := fakeParentTenant(t)
	s := newFakeSyncer(t, f)
	spec := parentSpec()
	spec.Source.Parent.Name = "missing"
	f.JSON("GET /application/applications", http.StatusOK, map[string]any{"applications": []any{}, "statistics": stats()})

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{spec}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionFailed, r.Action)
	assert.Contains(t, r.Err.Error(), `no web application "missing" of another tenant`)
	assert.Empty(t, f.Requests(http.MethodPost, "/application/applications"))
}

func TestParentSourceValidation(t *testing.T) {
	parse := func(t *testing.T, doc string) error {
		t.Helper()
		var m Manifest
		require.NoError(t, yaml.Unmarshal([]byte(doc), &m))
		return m.Validate()
	}

	assert.NoError(t, parse(t, `
applications:
  - name: devicemanagement
    owner: target
    source:
      parent: {}
`))
	err := parse(t, `
applications:
  - name: devicemanagement
    source:
      parent: {}
      github: {repo: a/b}
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutually exclusive")

	err = parse(t, `
software:
  - source:
      parent: {}
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only supported by web applications")
}

func TestParentSourceIsNotResolvedToFiles(t *testing.T) {
	_, err := NewSourceResolver(t.TempDir(), t.TempDir(), false).Resolve(Source{Parent: &ParentApplicationSource{}})
	assert.ErrorIs(t, err, errParentSourceNotResolvable)
}

// With owner: target, each target tenant clones the application its parent
// provides into its own copy
func TestTargetOwnedParentSourceCopyIsCreatedAndSubscribed(t *testing.T) {
	f := fakeParentTenant(t)
	s := newFakeSyncer(t, f)
	spec := parentSpec()
	spec.Owner = ApplicationOwnerTarget

	require.NoError(t, s.SyncApplicationsIn(context.Background(), context.Background(), []ApplicationSpec{spec}))

	require.Len(t, s.Results, 2, "deploy and subscribe: %+v", s.Results)
	assert.Equal(t, ActionCreated, s.Results[0].Action, s.Results[0].Detail)
	assert.Contains(t, s.Results[0].Detail, "copied from the application of tenant management")
	assert.Equal(t, "subscribed", s.Results[1].Detail)
	assert.Len(t, exactRequests(f, http.MethodPost, "/application/applications/1/clone"), 1)
	assert.Len(t, exactRequests(f, http.MethodDelete, "/application/applications/77"), 1)
}

func TestParentSourceDryRunDetail(t *testing.T) {
	spec := parentSpec()
	assert.Contains(t, plannedApplicationIdentity(spec), `clone of the application "devicemanagement"`)
}
