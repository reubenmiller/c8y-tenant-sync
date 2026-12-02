package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ownApplication is a web application named name owned by t123 (id 42)
func ownApplication(url, name, version string) map[string]any {
	app := ownDeviceManagement(url, version)
	app["name"] = name
	app["contextPath"] = name
	app["key"] = name + "-application-key"
	return app
}

func renamedSpec(previous ...string) ApplicationSpec {
	spec := hostedSpec()
	spec.RenamedFrom = previous
	return spec
}

func TestHostedApplicationRenamedFromPreviousName(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeHostedTenant(t, ownApplication(f.server.URL, "old-dm", "1025.15.3"))
	s, downloads := hostedSyncer(t, f, "1025.15.3")

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{renamedSpec("gone", "old-dm")}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionUpdated, r.Action, r.Detail)
	assert.Equal(t, `renamed from "old-dm"; version 1025.15.3 already active`, r.Detail)
	renames := putsWith(f, "42", "name")
	require.Len(t, renames, 1)
	assert.Equal(t, "devicemanagement", renames[0].Body["name"])
	assert.NotContains(t, renames[0].Body, "key", "the key is only changed when the entry sets it")
	assert.NotContains(t, renames[0].Body, "contextPath", "the context path is only changed when the entry sets it")
	assert.Equal(t, 0, *downloads)
	assert.Empty(t, exactRequests(f, http.MethodPost, "/application/applications"), "no second application is created")
	assert.Empty(t, f.Requests(http.MethodPost, "/tenant/tenants/t123/applications"), "the subscription of the renamed application counts")
	assert.Equal(t, ActionUnchanged, s.Results[len(s.Results)-1].Action)
}

func TestHostedApplicationRenamedAndUpgraded(t *testing.T) {
	f := newFakeC8y(t)
	old := ownApplication(f.server.URL, "old-dm", "1025.14.0")
	f = fakeHostedTenant(t, old)
	// The application is listed under its new name once it was renamed
	f.Handle("GET /application/applications", func(w http.ResponseWriter, r *http.Request) {
		app := map[string]any{}
		for k, v := range old {
			app[k] = v
		}
		if len(putsWith(f, "42", "name")) > 0 {
			app["name"] = "devicemanagement"
		}
		writeJSON(w, http.StatusOK, map[string]any{"applications": []map[string]any{app}, "statistics": stats()})
	})
	s, downloads := hostedSyncer(t, f, "1025.15.3")
	spec := renamedSpec("old-dm")
	spec.ContextPath = "dm"

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{spec}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionUpdated, r.Action, r.Detail)
	assert.Equal(t, `version 1025.14.0 -> 1025.15.3 (uploaded devicemanagement-1025.15.3.zip); renamed from "old-dm"; context path "old-dm" -> "dm"`, r.Detail)
	renames := putsWith(f, "42", "name")
	require.Len(t, renames, 1, "renamed together with the new context path in one update")
	assert.Equal(t, "dm", renames[0].Body["contextPath"])
	assert.Equal(t, 1, *downloads)
	assert.Empty(t, exactRequests(f, http.MethodPost, "/application/applications"), "no second application is created")
	assert.Len(t, f.Requests(http.MethodPost, "/application/applications/42/binaries"), 1, "the renamed application is upgraded")
}

func TestHostedApplicationWithoutPreviousNameIsCreated(t *testing.T) {
	f := fakeHostedTenant(t)
	s, _ := hostedSyncer(t, f, "1025.15.3")

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{renamedSpec("old-dm")}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionCreated, r.Action, r.Detail)
	assert.NotContains(t, r.Detail, "renamed")
	assert.Len(t, exactRequests(f, http.MethodPost, "/application/applications"), 1)
	assert.Empty(t, putsWith(f, "99", "name"))
}

func TestHostedApplicationRenameIgnoresForeignPreviousName(t *testing.T) {
	f := newFakeC8y(t)
	foreign := ownApplication(f.server.URL, "old-dm", "1025.15.3")
	foreign["owner"] = map[string]any{"tenant": map[string]any{"id": "t999"}}
	f = fakeHostedTenant(t, foreign)
	s, _ := hostedSyncer(t, f, "1025.15.3")

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{renamedSpec("old-dm")}))

	assert.Equal(t, ActionCreated, firstResult(s, "devicemanagement").Action)
	assert.Empty(t, putsWith(f, "42", "name"), "an application of another tenant is never renamed")
}

func TestHostedApplicationRenameAmbiguousWhenBothNamesExist(t *testing.T) {
	f := newFakeC8y(t)
	url := f.server.URL
	old := ownApplication(url, "old-dm", "1025.15.3")
	old["id"] = "43"
	f = fakeHostedTenant(t, ownDeviceManagement(url, "1025.15.3"), old)
	s, _ := hostedSyncer(t, f, "1025.15.3")

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{renamedSpec("old-dm")}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionFailed, r.Action)
	require.Error(t, r.Err)
	assert.Contains(t, r.Err.Error(), `ambiguous web application: applications named "devicemanagement" and "old-dm" (renamedFrom) both exist`)
	assert.Empty(t, f.Requests(http.MethodPut, "/application/applications/"), "nothing is changed")
}

func TestHostedApplicationRenameAmbiguousWithSeveralPreviousNames(t *testing.T) {
	f := newFakeC8y(t)
	url := f.server.URL
	older := ownApplication(url, "older-dm", "1025.15.3")
	older["id"] = "43"
	f = fakeHostedTenant(t, ownApplication(url, "old-dm", "1025.15.3"), older)
	s, _ := hostedSyncer(t, f, "1025.15.3")

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{renamedSpec("old-dm", "older-dm")}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionFailed, r.Action)
	require.Error(t, r.Err)
	assert.Contains(t, r.Err.Error(), `applications named "old-dm", "older-dm" (renamedFrom) all exist`)
	assert.Empty(t, f.Requests(http.MethodPut, "/application/applications/"))
}

func TestHostedApplicationKeyAndContextPathKeptInSync(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeHostedTenant(t, ownApplication(f.server.URL, "devicemanagement", "1025.15.3"))
	s, _ := hostedSyncer(t, f, "1025.15.3")
	spec := hostedSpec()
	spec.Key = "acme-dm-key"
	spec.ContextPath = "acme-dm"

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{spec}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionUpdated, r.Action, r.Detail)
	assert.Equal(t, `key "devicemanagement-application-key" -> "acme-dm-key"; context path "devicemanagement" -> "acme-dm"; version 1025.15.3 already active`, r.Detail)
	updates := putsWith(f, "42", "key")
	require.Len(t, updates, 1)
	assert.Equal(t, "acme-dm-key", updates[0].Body["key"])
	assert.Equal(t, "acme-dm", updates[0].Body["contextPath"])
	assert.NotContains(t, updates[0].Body, "name")
}

func TestHostedApplicationMatchingKeyAndContextPathUnchanged(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeHostedTenant(t, ownApplication(f.server.URL, "devicemanagement", "1025.15.3"))
	s, _ := hostedSyncer(t, f, "1025.15.3")
	spec := hostedSpec()
	spec.Key = "devicemanagement-application-key"
	spec.ContextPath = "devicemanagement"

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{spec}))

	assert.Equal(t, ActionUnchanged, firstResult(s, "devicemanagement").Action)
	assert.Empty(t, f.Requests(http.MethodPut, "/application/applications/42"))
}

func TestHostedApplicationRenameFailure(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeHostedTenant(t, ownApplication(f.server.URL, "old-dm", "1025.15.3"))
	f.JSON("PUT /application/applications/42", http.StatusConflict, map[string]any{"error": "applications/Duplicate", "message": "context path in use"})
	s, _ := hostedSyncer(t, f, "1025.15.3")

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{renamedSpec("old-dm")}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionFailed, r.Action)
	assert.Equal(t, "update name, key or context path", r.Detail)
	assert.Empty(t, f.Requests(http.MethodPost, "/tenant/tenants/t123/applications"), "a failed application is not subscribed")
}

func TestHostedApplicationRenameDryRun(t *testing.T) {
	f := fakeHostedTenant(t)
	s := newFakeSyncer(t, f)
	s.DryRun = true

	require.NoError(t, s.SyncApplications(context.Background(), []ApplicationSpec{renamedSpec("old-dm")}))

	r := firstResult(s, "devicemanagement")
	assert.Equal(t, ActionPlanned, r.Action)
	assert.Equal(t, `create tenant-owned copy if missing, upload the source when its version differs, then subscribe; rename from "old-dm" when found only under a previous name`, r.Detail)
	assert.Empty(t, f.Requests(http.MethodPut, "/application/applications/"))
}

func TestApplicationRenamedFromValidation(t *testing.T) {
	tests := []struct {
		name string
		apps []ApplicationSpec
		want string
	}{
		{"requires a source", []ApplicationSpec{{Name: "app", RenamedFrom: []string{"old"}}}, "applications[0]: renamedFrom requires a source"},
		{"empty", []ApplicationSpec{renamedSpec(" ")}, "applications[0].renamedFrom[0]: previous name must not be empty"},
		{"own name", []ApplicationSpec{renamedSpec("devicemanagement")}, `applications[0].renamedFrom[0]: previous name "devicemanagement" is the name of the application`},
		{"duplicate", []ApplicationSpec{renamedSpec("old", "old")}, `applications[0].renamedFrom[1]: duplicate previous name "old"`},
		{"declared", []ApplicationSpec{renamedSpec("cockpit"), {Name: "cockpit"}}, `applications[0].renamedFrom[0]: previous name "cockpit" is also declared as an application`},
		{"two entries", []ApplicationSpec{renamedSpec("old"), {Name: "other", Source: hostedSpec().Source, RenamedFrom: []string{"old"}}}, `applications[1].renamedFrom[0]: previous name "old" is also a previous name of "devicemanagement"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := (&Manifest{Applications: tt.apps}).Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}

	assert.NoError(t, (&Manifest{Applications: []ApplicationSpec{renamedSpec("old", "older")}}).Validate())
}
