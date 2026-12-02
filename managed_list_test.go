package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestManagedListYAML(t *testing.T) {
	var value struct {
		List ManagedList[string] `yaml:"list"`
	}

	require.NoError(t, yaml.Unmarshal([]byte("list: [a, b]\n"), &value))
	assert.Equal(t, AdditiveList("a", "b"), value.List)
	assert.False(t, value.List.Exact())

	require.NoError(t, yaml.Unmarshal([]byte("list:\n  mode: exact\n  items: [a]\n"), &value))
	assert.Equal(t, ExactList("a"), value.List)

	require.NoError(t, yaml.Unmarshal([]byte("list: {mode: exact}\n"), &value))
	assert.True(t, value.List.Exact())
	assert.False(t, value.List.IsZero(), "an empty exact list removes everything, so it is not empty")

	value.List = ManagedList[string]{}
	require.NoError(t, yaml.Unmarshal([]byte("list:\n"), &value))
	assert.True(t, value.List.IsZero())

	assert.ErrorContains(t, yaml.Unmarshal([]byte("list: a\n"), &value), "must be a list or an object with mode (additive or exact) and items")
	assert.ErrorContains(t, yaml.Unmarshal([]byte("list: {mode: exact, values: [a]}\n"), &value), "field values not found")
}

func TestManagedListJSON(t *testing.T) {
	type doc struct {
		List ManagedList[string] `json:"list,omitempty,omitzero"`
	}
	for _, tc := range []struct {
		value ManagedList[string]
		json  string
	}{
		{AdditiveList("a"), `{"list":["a"]}`},
		{ManagedList[string]{Mode: ListModeAdditive, Items: []string{"a"}}, `{"list":["a"]}`},
		{ExactList("a"), `{"list":{"mode":"exact","items":["a"]}}`},
		{ExactList[string](), `{"list":{"mode":"exact"}}`},
		{ManagedList[string]{}, `{}`},
	} {
		raw, err := json.Marshal(doc{tc.value})
		require.NoError(t, err)
		assert.JSONEq(t, tc.json, string(raw))

		var back doc
		require.NoError(t, json.Unmarshal(raw, &back))
		assert.Equal(t, tc.value.Exact(), back.List.Exact())
		assert.Equal(t, tc.value.Len(), back.List.Len())
	}
}

func TestSchemaManagedLists(t *testing.T) {
	schema := compileSchema(t)
	for _, valid := range []string{
		"globalRoles:\n  - name: a\n    permissions: [ROLE_A]\n",
		"globalRoles:\n  - name: a\n    permissions:\n      mode: exact\n      items: [ROLE_A]\n",
		"users:\n  - userName: a\n    globalRoles: {mode: exact, items: [ops]}\n",
		"tenants:\n  - domain: a.example.invalid\n    applications: {mode: exact, items: [cockpit]}\n",
		"applications:\n  - name: devicemanagement\n    extensions: {mode: exact, items: [my-plugin]}\n",
		"digitalTwin:\n  managedBy: tenant-sync\n  mode: exact\n",
	} {
		assert.NoError(t, validateYAML(t, schema, []byte(valid)), valid)
	}
	for _, invalid := range []string{
		"globalRoles:\n  - name: a\n    permissions: {mode: replace, items: [ROLE_A]}\n",
		"globalRoles:\n  - name: a\n    permissions: {mode: exact, values: [ROLE_A]}\n",
		"globalRoles:\n  - name: a\n    permissions: ROLE_A\n",
		"digitalTwin:\n  managedBy: tenant-sync\n  prune: true\n",
	} {
		assert.Error(t, validateYAML(t, schema, []byte(invalid)), invalid)
	}
}

func TestValidateManagedLists(t *testing.T) {
	testCases := []struct {
		name     string
		content  string
		expected string
	}{
		{"unknown mode", "globalRoles:\n  - name: a\n    permissions: {mode: replace}\n", `globalRoles[0].permissions.mode: unknown mode "replace": supported values are additive, exact`},
		{"exact on a built-in role", "globalRoles:\n  - name: Admins\n    permissions: {mode: exact, items: [ROLE_A]}\n", `globalRoles[0].permissions: "Admins" is a built-in global role: its permissions can only be extended (remove mode exact)`},
		{"item path of the object form", "globalRoles:\n  - name: a\n    permissions: {mode: exact, items: [ROLE_A, \" \"]}\n", "globalRoles[0].permissions.items[1]: permission must not be empty"},
		{"user global roles", "users:\n  - userName: a\n    globalRoles: {mode: exact, items: [\"\"]}\n", "users[0].globalRoles.items[0]: global role must not be empty"},
		{"tenant subscriptions", "tenants:\n  - domain: a.example.invalid\n    applications: {mode: all}\n", `tenants[0].applications.mode: unknown mode "all"`},
		{"extensions", "applications:\n  - name: app\n    extensions: {mode: exact, items: [{name: \"\"}]}\n", "applications[0].extensions.items[0]: name is required"},
		{"digital twin without managedBy", "digitalTwin:\n  mode: exact\n", "digitalTwin: mode exact requires managedBy"},
		{"digital twin prune is gone", "digitalTwin:\n  managedBy: x\n  prune: true\n", "field prune not found"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadManifest(writeManifest(t, tc.content))
			assert.ErrorContains(t, err, tc.expected)
		})
	}

	// A built-in global role can still be extended, and an absent role may
	// keep its exact permissions
	_, err := LoadManifest(writeManifest(t, "globalRoles:\n  - name: admins\n    permissions: [ROLE_A]\n  - name: gone\n    state: absent\n    permissions: {mode: exact}\n"))
	assert.NoError(t, err)
}

func TestMergeManagedListMode(t *testing.T) {
	key := func(s string) string { return s }
	merged := mergeManagedList(ExactList("a", "b"), AdditiveList("c"), key)
	assert.Equal(t, ExactList("a", "b", "c"), merged, "a plain list adds items without switching exact mode off")

	merged = mergeManagedList(ExactList("a"), ManagedList[string]{Mode: ListModeAdditive, Items: []string{"b"}}, key)
	assert.False(t, merged.Exact(), "a later file can switch the mode back")
}

// fakeGlobalRoleWithPermissions serves global role 42 "operators" with the
// given permissions, and answers their assignment and removal
func fakeGlobalRoleWithPermissions(f *fakeC8y, permissions ...string) {
	f.JSON("GET /user/t123/groupByName/operators", http.StatusOK, map[string]any{"id": "42", "name": "operators", "self": "http://example/user/t123/groups/42"})
	references := []map[string]any{}
	for _, name := range permissions {
		references = append(references, map[string]any{"role": map[string]any{"id": name, "name": name}})
	}
	f.JSON("GET /user/t123/groups/42/roles", http.StatusOK, map[string]any{"references": references, "statistics": stats()})
	for _, name := range []string{"ROLE_INVENTORY_READ", "ROLE_ALARM_READ", "ROLE_EVENT_READ"} {
		f.JSON("GET /user/roles/"+name, http.StatusOK, map[string]any{"id": name, "name": name, "self": "http://example/user/roles/" + name})
		f.Handle("DELETE /user/t123/groups/42/roles/"+name, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	}
	f.JSON("POST /user/t123/groups/42/roles", http.StatusCreated, map[string]any{})
}

func TestSyncGlobalRolePermissionsExact(t *testing.T) {
	f := newFakeC8y(t)
	fakeGlobalRoleWithPermissions(f, "ROLE_INVENTORY_READ", "ROLE_EVENT_READ")
	fakeSyncUserGroups(f, "tenant-sync", map[string]any{"id": "2", "name": "admins"})
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncGlobalRoles(context.Background(), []GlobalRoleSpec{{
		Name: "operators", Permissions: ExactList("ROLE_INVENTORY_READ", "ROLE_ALARM_READ"),
	}}))

	r := resultFor(t, s, SectionGlobalRoles)
	require.NoError(t, r.Err)
	assert.Equal(t, ActionUpdated, r.Action)
	assert.Equal(t, "assigned permissions: ROLE_ALARM_READ; removed permissions (not listed, mode exact): ROLE_EVENT_READ", r.Detail)
	assert.Len(t, f.Requests(http.MethodPost, "/user/t123/groups/42/roles"), 1)
	assert.Len(t, f.Requests(http.MethodDelete, "/user/t123/groups/42/roles/ROLE_EVENT_READ"), 1)
	assert.Len(t, f.Requests(http.MethodDelete, "/user/t123/groups/42/roles/"), 1, "only the unlisted permission is removed")
}

func TestSyncGlobalRolePermissionsAdditiveKeepsOthers(t *testing.T) {
	f := newFakeC8y(t)
	fakeGlobalRoleWithPermissions(f, "ROLE_INVENTORY_READ", "ROLE_EVENT_READ")
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncGlobalRoles(context.Background(), []GlobalRoleSpec{{
		Name: "operators", Permissions: AdditiveList("ROLE_INVENTORY_READ"),
	}}))

	r := resultFor(t, s, SectionGlobalRoles)
	assert.Equal(t, ActionUnchanged, r.Action)
	assert.Empty(t, f.Requests(http.MethodDelete, "/user/t123/groups/42/roles"))
	assert.Empty(t, f.Requests(http.MethodGet, "/user/currentUser"), "additive roles do not need the sync user")
}

func TestSyncGlobalRolePermissionsExactRefusedForSyncUserRole(t *testing.T) {
	f := newFakeC8y(t)
	fakeGlobalRoleWithPermissions(f, "ROLE_INVENTORY_READ", "ROLE_EVENT_READ")
	fakeSyncUserGroups(f, "tenant-sync", map[string]any{"id": "42", "name": "operators"})
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncGlobalRoles(context.Background(), []GlobalRoleSpec{{
		Name: "operators", Permissions: ExactList("ROLE_INVENTORY_READ", "ROLE_ALARM_READ"),
	}}))

	r := resultFor(t, s, SectionGlobalRoles)
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorIs(t, r.Err, errSyncUserGlobalRolePermissions)
	assert.ErrorContains(t, r.Err, `tenant-sync belongs to "operators" and would lose ROLE_EVENT_READ`)
	assert.Empty(t, f.Requests(http.MethodPost, "/user/t123/groups/42/roles"), "nothing is changed on the role")
	assert.Empty(t, f.Requests(http.MethodDelete, "/user/t123/groups/42/roles"))

	// Without a permission to remove, the role of the sync user is synced
	s = newFakeSyncer(t, f)
	require.NoError(t, s.SyncGlobalRoles(context.Background(), []GlobalRoleSpec{{
		Name: "operators", Permissions: ExactList("ROLE_INVENTORY_READ", "ROLE_EVENT_READ", "ROLE_ALARM_READ"),
	}}))
	r = resultFor(t, s, SectionGlobalRoles)
	require.NoError(t, r.Err)
	assert.Equal(t, "assigned permissions: ROLE_ALARM_READ", r.Detail)
}

func TestSyncGlobalRolePermissionsExactDryRun(t *testing.T) {
	s := &Syncer{DryRun: true}
	require.NoError(t, s.SyncGlobalRoles(context.Background(), []GlobalRoleSpec{{
		Name: "operators", Permissions: ExactList("ROLE_INVENTORY_READ"),
	}}))
	r := resultFor(t, s, SectionGlobalRoles)
	assert.Equal(t, "ensure global role with permissions: ROLE_INVENTORY_READ; mode exact: permissions which are not listed are removed", r.Detail)
}

// fakeUserGroups serves the global roles of user u1 and answers removing the
// user from them
func fakeUserGroups(f *fakeC8y, groups ...map[string]any) {
	references := []map[string]any{}
	for _, group := range groups {
		references = append(references, map[string]any{"group": group})
		f.Handle("DELETE /user/t123/groups/"+group["id"].(string)+"/users/u1", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	}
	f.JSON("GET /user/t123/users/u1/groups", http.StatusOK, map[string]any{"references": references, "statistics": stats()})
}

func TestSyncUserGlobalRolesExact(t *testing.T) {
	f := fakeUsers(t, existingUser)
	fakeCurrentUser(f, "tenant-sync")
	fakeUserGroups(f, map[string]any{"id": "1", "name": "operators"}, map[string]any{"id": "2", "name": "readers"})
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncUsers(context.Background(), []UserSpec{{
		Username: "berlin-ops@example.com", GlobalRoles: ExactList("operators"),
	}}))

	r := resultFor(t, s, SectionUsers)
	require.NoError(t, r.Err)
	assert.Equal(t, ActionUpdated, r.Action)
	assert.Equal(t, "removed global roles (not listed, mode exact): readers", r.Detail)
	assert.Len(t, f.Requests(http.MethodDelete, "/user/t123/groups/2/users/u1"), 1)
	assert.Empty(t, f.Requests(http.MethodDelete, "/user/t123/groups/1/users/u1"))
}

func TestSyncUserGlobalRolesExactDryRun(t *testing.T) {
	f := fakeUsers(t, existingUser)
	fakeCurrentUser(f, "tenant-sync")
	fakeUserGroups(f, map[string]any{"id": "1", "name": "operators"}, map[string]any{"id": "2", "name": "readers"})
	s := newDryRunReaderSyncer(f)

	require.NoError(t, s.SyncUsers(context.Background(), []UserSpec{{
		Username: "berlin-ops@example.com", GlobalRoles: ExactList("operators"),
	}}))

	r := resultFor(t, s, SectionUsers)
	assert.Equal(t, ActionPlanned, r.Action)
	assert.Equal(t, "remove global roles (not listed, mode exact): readers", r.Detail)
	assertOnlyReads(t, f)
}

func TestSyncUserGlobalRolesExactRefusedForSyncUser(t *testing.T) {
	f := fakeUsers(t, existingUser)
	fakeCurrentUser(f, "berlin-ops@example.com")
	fakeUserGroups(f, map[string]any{"id": "1", "name": "operators"}, map[string]any{"id": "2", "name": "admins"})
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncUsers(context.Background(), []UserSpec{{
		Username: "berlin-ops@example.com", GlobalRoles: ExactList("operators"),
	}}))

	r := resultFor(t, s, SectionUsers)
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorIs(t, r.Err, errSyncUserExact)
	assert.Empty(t, f.Requests(http.MethodDelete, "/user/t123/groups"))
}

func TestApplicationExtensionsExactRemovesUnlisted(t *testing.T) {
	f := fakeExtensionTenant(t,
		ownWebApp(map[string]any{
			"my-widget@1.2.0":      []string{"my-widgetModule"},
			"hand-installed@1.0.0": []string{"hand-installedModule"},
			"legacy-remote":        []string{"LegacyModule"},
		}),
		extension("77", "my-widget-plugin", "my-widget", "t123", extVersion("1.2.0", "latest")),
		extension("81", "hand-installed", "hand-installed", "t123", extVersion("1.0.0", "latest")),
	)
	f.Handle("PUT /application/applications/42", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"id": "42"})
	})
	s := newFakeSyncer(t, f)

	s.syncApplicationExtensions(context.Background(), ApplicationSpec{
		Name: "devicemanagement", Extensions: ExactList(ApplicationExtensionSpec{Name: "my-widget-plugin"}),
	})

	results := resultsByItem(s)
	assert.Equal(t, ActionUnchanged, results["devicemanagement/my-widget-plugin"].Action)
	assert.Equal(t, ActionUpdated, results["devicemanagement/hand-installed"].Action)
	assert.Equal(t, "removed version 1.0.0 (not listed, mode exact)", results["devicemanagement/hand-installed"].Detail)

	puts := exactRequests(f, http.MethodPut, "/application/applications/42")
	require.Len(t, puts, 1)
	remotes := puts[0].Body["config"].(map[string]any)["remotes"].(map[string]any)
	assert.Contains(t, remotes, "my-widget@1.2.0")
	assert.NotContains(t, remotes, "hand-installed@1.0.0")
	assert.Contains(t, remotes, "legacy-remote", "remotes which are not extensions are kept")
}

func TestApplicationExtensionsExactKeepsUnlistedWhenAListedOneFails(t *testing.T) {
	f := fakeExtensionTenant(t,
		ownWebApp(map[string]any{"hand-installed@1.0.0": []string{"hand-installedModule"}}),
		extension("81", "hand-installed", "hand-installed", "t123", extVersion("1.0.0", "latest")),
	)
	s := newFakeSyncer(t, f)

	s.syncApplicationExtensions(context.Background(), ApplicationSpec{
		Name: "devicemanagement", Extensions: ExactList(ApplicationExtensionSpec{Name: "Hand Installed Typo"}),
	})

	results := resultsByItem(s)
	assert.Equal(t, ActionFailed, results["devicemanagement/Hand Installed Typo"].Action)
	assert.Equal(t, ActionSkipped, results["devicemanagement/extensions"].Action)
	assert.Contains(t, results["devicemanagement/extensions"].Detail, "kept because a listed extension could not be resolved: hand-installed")
	assert.Empty(t, exactRequests(f, http.MethodPut, "/application/applications/42"))
}

func TestApplicationExtensionsExactDryRun(t *testing.T) {
	s := &Syncer{DryRun: true}
	s.syncApplicationExtensions(context.Background(), ApplicationSpec{Name: "devicemanagement", Extensions: ExactList[ApplicationExtensionSpec]()})
	r := resultFor(t, s, SectionApplications)
	assert.Equal(t, "devicemanagement/extensions", r.Item)
	assert.Equal(t, "remove the installed extensions which are not listed (mode exact)", r.Detail)
}

func TestChildTenantExactUnsubscribesUnlisted(t *testing.T) {
	apps := append(builtinApps(), fakeApp{ID: "9", Name: DefaultCredentialsApplication, Type: "MICROSERVICE", Owner: "t123"})
	// t456 is subscribed to smartrule, web-app, its own application and the
	// credentials application
	apps = append(apps, fakeApp{ID: "10", Name: "customer-app", Type: "HOSTED", Owner: "t456"})
	f := fakeApplicationTenant(t, apps, "smartrule", "web-app", "customer-app", DefaultCredentialsApplication)
	f.JSON("GET /tenant/tenants", http.StatusOK, map[string]any{"tenants": []any{existingCustomerTenant()}, "statistics": stats()})
	f.Handle("DELETE /tenant/tenants/t456/applications/3", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncTenants(context.Background(), []ChildTenantSpec{{
		Domain: customerDomain, Applications: ExactList("smartrule"),
	}}))

	r := resultFor(t, s, SectionTenants)
	require.NoError(t, r.Err)
	assert.Equal(t, ActionUpdated, r.Action)
	assert.Equal(t, "id: t456; unsubscribed (not listed, mode exact): web-app", r.Detail)
	deletes := f.Requests(http.MethodDelete, "/tenant/tenants/t456/applications")
	require.Len(t, deletes, 1, "the tenant's own application and the credentials application are kept")
	assert.Equal(t, "/tenant/tenants/t456/applications/3", deletes[0].Path)
}

func TestChildTenantExactKeepsForeignOwnedSubscription(t *testing.T) {
	f := fakeApplicationTenant(t, builtinApps(), "smartrule", "web-app")
	f.JSON("GET /tenant/tenants", http.StatusOK, map[string]any{"tenants": []any{existingCustomerTenant()}, "statistics": stats()})
	f.JSON("DELETE /tenant/tenants/t456/applications/3", http.StatusForbidden, forbidden)
	s := newFakeSyncer(t, f)

	require.NoError(t, s.SyncTenants(context.Background(), []ChildTenantSpec{{
		Domain: customerDomain, Applications: ExactList("smartrule"),
	}}))

	r := resultFor(t, s, SectionTenants)
	require.NoError(t, r.Err)
	assert.Contains(t, r.Detail, `kept "web-app": unsubscribe denied: the application is owned by tenant management`)
}

func TestChildTenantsExactDryRun(t *testing.T) {
	s := &Syncer{DryRun: true}
	require.NoError(t, s.SyncTenants(context.Background(), []ChildTenantSpec{{Domain: customerDomain, Applications: ExactList("cockpit")}}))
	r := resultFor(t, s, SectionTenants)
	assert.Contains(t, r.Detail, "; subscribe: cockpit; mode exact: subscriptions which are not listed are removed")
}
