package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With owner: target, the extensions (here shared by the management tenant)
// are installed into the web application owned by each target tenant, once
// per target rather than once per run
func TestTargetOwnedApplicationExtensionsAreInstalledPerTarget(t *testing.T) {
	f := fakeExtensionTenant(t,
		ownWebApp(nil),
		extension("77", "deployment-manager-ui", "deployment-manager-ui", "management", extVersion("1.0.0", "latest")),
	)
	f.Handle("PUT /application/applications/42", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"id": "42"})
	})
	s := newFakeSyncer(t, f)
	spec := ApplicationSpec{
		Name:       "devicemanagement",
		Owner:      ApplicationOwnerTarget,
		Extensions: AdditiveList([]ApplicationExtensionSpec{{Name: "deployment-manager-ui"}}...),
	}

	s.activeTarget = &Target{TenantID: "t123"}
	require.NoError(t, s.SyncApplicationsIn(context.Background(), context.Background(), []ApplicationSpec{spec}))
	r := resultsByItem(s)["devicemanagement/deployment-manager-ui"]
	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	puts := exactRequests(f, http.MethodPut, "/application/applications/42")
	require.Len(t, puts, 1)
	remotes := puts[0].Body["config"].(map[string]any)["remotes"].(map[string]any)
	assert.Contains(t, remotes, "deployment-manager-ui@1.0.0")

	// The next target is handled again (and owns no copy in this fake)
	s.Results = nil
	s.activeTarget = &Target{TenantID: "t456"}
	require.NoError(t, s.SyncApplicationsIn(context.Background(), context.Background(), []ApplicationSpec{spec}))
	r = resultsByItem(s)["devicemanagement/deployment-manager-ui"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, `owned by tenant t456`)
}

// The management tenant owns the built-in applications of every tenant, so a
// copy or extensions are never written into an application it owns
func TestManagementOwnedApplicationIsNotChanged(t *testing.T) {
	builtin := ownWebApp(nil)
	builtin["owner"] = map[string]any{"tenant": map[string]any{"id": "management"}}
	f := fakeExtensionTenant(t, builtin, extension("77", "my-widget-plugin", "my-widget", "management", extVersion("1.2.0", "latest")))
	s := newFakeSyncer(t, f)
	s.baseTenantID = ManagementTenant

	s.syncApplicationExtensions(context.Background(), ApplicationSpec{
		Name:       "devicemanagement",
		Extensions: AdditiveList([]ApplicationExtensionSpec{{Name: "my-widget-plugin"}}...),
	})
	r := resultFor(t, s, SectionApplications)
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, "owner: target")

	s.Results = nil
	_, ok := s.ensureHostedApplication(context.Background(), hostedSpec())
	assert.False(t, ok)
	r = resultFor(t, s, SectionApplications)
	assert.ErrorContains(t, r.Err, "owned by the management tenant")
	assert.Empty(t, f.Requests(http.MethodPut, "/application/applications"))
	assert.Empty(t, f.Requests(http.MethodPost, "/application/applications"))
}

func TestApplicationOwnerValidation(t *testing.T) {
	spec := hostedSpec()
	spec.Owner = "tenant"
	err := (&Manifest{Applications: []ApplicationSpec{spec}}).Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `owner must be current or target, got "tenant"`)

	err = (&Manifest{Applications: []ApplicationSpec{{Name: "cockpit", Owner: ApplicationOwnerTarget}}}).Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "owner: target requires a source or extensions")

	spec.Owner = ApplicationOwnerTarget
	assert.NoError(t, (&Manifest{Applications: []ApplicationSpec{spec}}).Validate())
}

// With owner: target and a source, the copy is created in the target tenant
// (the tenant of ctx) and the target tenant subscribes to its copy
func TestTargetOwnedApplicationCopyIsCreatedAndSubscribed(t *testing.T) {
	f := fakeHostedTenant(t)
	s, _ := hostedSyncer(t, f, "1025.15.3")
	spec := hostedSpec()
	spec.Owner = ApplicationOwnerTarget

	require.NoError(t, s.SyncApplicationsIn(context.Background(), context.Background(), []ApplicationSpec{spec}))

	results := s.Results
	require.Len(t, results, 2, "deploy and subscribe")
	assert.Equal(t, ActionCreated, results[0].Action, results[0].Detail)
	assert.Contains(t, results[0].Detail, "tenant-owned copy")
	assert.Equal(t, ActionUpdated, results[1].Action, results[1].Detail)
	assert.Equal(t, "subscribed", results[1].Detail)
	created := exactRequests(f, http.MethodPost, "/application/applications")
	require.Len(t, created, 1)
	assert.Equal(t, "t123-devicemanagement-application-key", created[0].Body["key"])
	subscribe := f.Requests(http.MethodPost, "/tenant/tenants/t123/applications")
	require.Len(t, subscribe, 1)
	assert.Contains(t, subscribe[0].Body["application"].(map[string]any)["self"], "/application/applications/99")
}
