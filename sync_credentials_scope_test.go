package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSectionDeclaredCoversEverySection(t *testing.T) {
	for _, section := range SectionOrder {
		_, ok := sectionDeclared[section]
		assert.True(t, ok, "section %s has no entry in sectionDeclared", section)
	}
	assert.Len(t, sectionDeclared, len(SectionOrder))
}

func TestServiceUserRolesFor(t *testing.T) {
	common := sectionServiceUserRoles["common"]

	t.Run("only the declared sections", func(t *testing.T) {
		m := &Manifest{TenantOptions: []TenantOptionSpec{{Category: "c", Key: "k", Value: "v"}}}
		roles := serviceUserRolesFor(m, nil, nil)
		assert.Subset(t, roles, common)
		assert.Contains(t, roles, "ROLE_OPTION_MANAGEMENT_ADMIN")
		assert.NotContains(t, roles, "ROLE_USER_MANAGEMENT_ADMIN")
		assert.NotContains(t, roles, "ROLE_INVENTORY_ADMIN")
		assert.True(t, slices.IsSorted(roles))
	})

	t.Run("sections excluded by --only need no roles", func(t *testing.T) {
		m := &Manifest{
			TenantOptions: []TenantOptionSpec{{Category: "c", Key: "k", Value: "v"}},
			Users:         []UserSpec{{Username: "a"}},
		}
		roles := serviceUserRolesFor(m, []string{SectionUsers}, nil)
		assert.Contains(t, roles, "ROLE_USER_MANAGEMENT_ADMIN")
		assert.NotContains(t, roles, "ROLE_OPTION_MANAGEMENT_ADMIN")
	})

	t.Run("only applications owned by the target need roles", func(t *testing.T) {
		synced := &Manifest{Applications: []ApplicationSpec{{Name: "cockpit"}}}
		assert.ElementsMatch(t, common, serviceUserRolesFor(synced, nil, nil), "subscribed from the parent")

		owned := &Manifest{Applications: []ApplicationSpec{{Name: "cockpit"}, {Name: "devicemanagement", Owner: ApplicationOwnerTarget}}}
		roles := serviceUserRolesFor(owned, nil, nil)
		assert.Contains(t, roles, "ROLE_APPLICATION_MANAGEMENT_ADMIN")
		assert.Contains(t, roles, "ROLE_TENANT_MANAGEMENT_ADMIN")
	})

	t.Run("an empty manifest needs only the lookups", func(t *testing.T) {
		assert.ElementsMatch(t, common, serviceUserRolesFor(&Manifest{}, nil, nil))
	})

	t.Run("hooks and commands get all section roles", func(t *testing.T) {
		withHook := &Manifest{Hooks: HooksSpec{Post: []HookSpec{{Name: "x", Run: "true"}}}}
		assert.ElementsMatch(t, serviceUserRequiredRoles, serviceUserRolesFor(withHook, nil, nil))

		withCommands := &Manifest{Commands: []CommandGroupSpec{{Name: "x"}}}
		assert.ElementsMatch(t, serviceUserRequiredRoles, serviceUserRolesFor(withCommands, nil, nil))
		assert.ElementsMatch(t, common, serviceUserRolesFor(withCommands, []string{SectionUsers}, nil), "commands excluded by --only")

		sectionHook := &Manifest{Hooks: HooksSpec{Sections: map[string]SectionHooksSpec{SectionSoftware: {Pre: []HookSpec{{Name: "x", Run: "true"}}}}}}
		assert.ElementsMatch(t, serviceUserRequiredRoles, serviceUserRolesFor(sectionHook, nil, nil))
		assert.ElementsMatch(t, common, serviceUserRolesFor(sectionHook, []string{SectionUsers}, nil), "section hooks of sections excluded by --only")
	})

	t.Run("kept subscriptions get all section roles", func(t *testing.T) {
		creds := &TargetCredentials{Application: "tenant-sync", KeepSubscriptions: true}
		assert.ElementsMatch(t, serviceUserRequiredRoles, serviceUserRolesFor(&Manifest{}, nil, creds))
	})

	t.Run("additional roles", func(t *testing.T) {
		creds := &TargetCredentials{Roles: []string{"ROLE_ALARM_ADMIN", " ROLE_ALARM_ADMIN "}}
		roles := serviceUserRolesFor(&Manifest{}, nil, creds)
		assert.Contains(t, roles, "ROLE_ALARM_ADMIN")
		assert.Len(t, roles, len(common)+1)
	})
}

func TestTemporaryApplicationName(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	a, err := newTemporaryApplicationName(now)
	require.NoError(t, err)
	b, err := newTemporaryApplicationName(now)
	require.NoError(t, err)
	assert.Regexp(t, `^tenant-sync-[0-9a-z]{6}-[0-9a-z]{3}$`, a)
	assert.Len(t, a, 22, "microservice names must be under 23 characters")
	assert.Less(t, len(a), 23)

	// The time part has a fixed width, so the name doesn't grow over time
	for _, at := range []time.Time{temporaryApplicationEpoch, now.AddDate(60, 0, 0)} {
		name, err := newTemporaryApplicationName(at)
		require.NoError(t, err)
		assert.Len(t, name, 22, at)
		created, ok := temporaryApplicationCreated(name)
		require.True(t, ok)
		assert.True(t, created.Equal(at), at)
	}
	assert.NotEqual(t, a, b, "concurrent runs get different names")

	created, ok := temporaryApplicationCreated(a)
	require.True(t, ok)
	assert.True(t, created.Equal(now))

	for _, name := range []string{
		"tenant-sync",
		"tenant-sync-prod",
		"tenant-sync-prod-abc", // "prod" is a valid base 36 number, but before the epoch
		"tenant-sync-tbx1k2-ab",
		"tenant-sync-tbx1k2-ABC",
		"other-tbx1k2-abc",
	} {
		_, ok := temporaryApplicationCreated(name)
		assert.False(t, ok, name)
	}
}

func TestValidateCredentials(t *testing.T) {
	spec := &TargetsSpec{AllChildren: true, Credentials: &TargetCredentials{KeepSubscriptions: true}}
	require.ErrorContains(t, spec.Validate(), "keepSubscriptions requires credentials.application")

	spec = &TargetsSpec{AllChildren: true, Credentials: &TargetCredentials{Roles: []string{"inventory"}}}
	require.ErrorContains(t, spec.Validate(), `"inventory" is not a role`)

	spec = &TargetsSpec{AllChildren: true, Credentials: &TargetCredentials{Application: "tenant-sync-production1"}}
	require.ErrorContains(t, spec.Validate(), "must be under 23 characters")

	spec = &TargetsSpec{AllChildren: true, Credentials: &TargetCredentials{Application: "tenant-sync-production", KeepSubscriptions: true, Roles: []string{"ROLE_ALARM_ADMIN"}}}
	require.NoError(t, spec.Validate())
}

// withTemporaryApplication adds the create and delete endpoints of the
// placeholder application to the fake. The created application has the
// requested roles.
func withTemporaryApplication(t *testing.T, f *fakeC8y, state *fakeServiceUsers) {
	f.Handle("POST /application/applications", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		state.mu.Lock()
		defer state.mu.Unlock()
		state.requiredRoles = nil
		for _, role := range body["requiredRoles"].([]any) {
			state.requiredRoles = append(state.requiredRoles, role.(string))
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"id": "100", "name": body["name"], "type": "MICROSERVICE",
			"self": f.server.URL + "/application/applications/100", "requiredRoles": state.requiredRoles,
		})
	})
	f.Handle("DELETE /application/applications/100", func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		for tenant := range state.subscriptions {
			delete(state.subscriptions, tenant)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func TestServiceUserCredentialsTemporaryApplication(t *testing.T) {
	noServiceUserRetryDelay(t)
	f, state := newFakeServiceUsers(t, nil, nil)
	withTemporaryApplication(t, f, state)
	s := newFakeSyncer(t, f)
	targets := serviceUserTargets()
	roles := serviceUserRolesFor(&Manifest{TenantOptions: []TenantOptionSpec{{Category: "c", Key: "k", Value: "v"}}}, nil, nil)

	var err error
	var release releaseCredentials
	stdout, _ := captureStdio(t, func() {
		release, err = s.resolveServiceUserCredentials(context.Background(), targets, &TargetsSpec{}, roles)
	})
	require.NoError(t, err)
	require.NotNil(t, release)

	created := f.Requests(http.MethodPost, "/application/applications")
	require.Len(t, created, 1)
	name, _ := created[0].Body["name"].(string)
	_, temporary := temporaryApplicationCreated(name)
	assert.True(t, temporary, "unique temporary name: %s", name)
	assert.Equal(t, name, created[0].Body["contextPath"])
	assert.ElementsMatch(t, roles, state.requiredRoles, "only the roles of the declared sections")
	assert.Empty(t, f.Requests(http.MethodPut, "/application/applications/100"), "created with its roles")
	assert.Contains(t, stdout, "Created temporary credentials application")

	require.NotNil(t, targets[0].Auth)
	require.NotNil(t, targets[1].Auth)
	assert.ElementsMatch(t, roles, state.userRoles[targets[0].Auth.Username])

	assert.Empty(t, f.Requests(http.MethodDelete, "/application/applications/100"), "not deleted before the run is done")
	stdout, _ = captureStdio(t, func() {
		err = release(context.Background())
	})
	require.NoError(t, err)
	deleted := f.Requests(http.MethodDelete, "/application/applications/100")
	require.Len(t, deleted, 1)
	assert.Equal(t, "force=true", deleted[0].Query, "forced delete unsubscribes every tenant")
	assert.Empty(t, state.subscriptions)
	assert.Contains(t, stdout, "Deleted temporary credentials application")
}

func TestServiceUserCredentialsTemporaryApplicationReleasedOnError(t *testing.T) {
	noServiceUserRetryDelay(t)
	f, state := newFakeServiceUsers(t, nil, nil)
	withTemporaryApplication(t, f, state)
	f.JSON("POST /tenant/tenants/t300/applications", http.StatusForbidden, map[string]any{"error": "forbidden"})
	s := newFakeSyncer(t, f)

	var err error
	var release releaseCredentials
	captureStdio(t, func() {
		release, err = s.resolveServiceUserCredentials(context.Background(), serviceUserTargets(), &TargetsSpec{}, sectionServiceUserRoles["common"])
	})
	require.ErrorContains(t, err, "failed to subscribe")
	require.NotNil(t, release, "the application created before the error is released")
	captureStdio(t, func() { err = release(context.Background()) })
	require.NoError(t, err)
	assert.Len(t, f.Requests(http.MethodDelete, "/application/applications/100"), 1)
}

func TestServiceUserCredentialsNamedApplicationIsUnsubscribed(t *testing.T) {
	noServiceUserRetryDelay(t)
	roles := sectionServiceUserRoles["common"]
	f, state := newFakeServiceUsers(t, serviceUserRequiredRoles, map[string][]string{
		"t200": serviceUserRequiredRoles, // left by a kept or killed run, with more roles than needed
	})
	s := newFakeSyncer(t, f)
	targets := serviceUserTargets()
	spec := &TargetsSpec{Credentials: &TargetCredentials{Application: DefaultCredentialsApplication}}

	var err error
	var release releaseCredentials
	stdout, _ := captureStdio(t, func() {
		release, err = s.resolveServiceUserCredentials(context.Background(), targets, spec, roles)
	})
	require.NoError(t, err)
	require.NotNil(t, release)
	assert.Empty(t, f.Requests(http.MethodPost, "/application/applications"), "the named application exists")
	assert.ElementsMatch(t, roles, state.requiredRoles, "reduced to the roles of this run")
	assert.Contains(t, stdout, `Re-subscribing credentials application "tenant-sync" to tenant t200`, "the extra roles are dropped")
	assert.ElementsMatch(t, roles, state.userRoles[targets[0].Auth.Username])

	captureStdio(t, func() { err = release(context.Background()) })
	require.NoError(t, err)
	assert.Len(t, f.Requests(http.MethodDelete, "/tenant/tenants/t200/applications/100"), 2, "re-subscribe and release")
	assert.Len(t, f.Requests(http.MethodDelete, "/tenant/tenants/t300/applications/100"), 1)
	assert.Empty(t, f.Requests(http.MethodDelete, "/application/applications/100"), "a named application is kept")
	assert.NotContains(t, state.subscriptions, "t200")
	assert.NotContains(t, state.subscriptions, "t300")
}

func TestRemoveStaleTemporaryApplications(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	stale, err := newTemporaryApplicationName(now.Add(-48 * time.Hour))
	require.NoError(t, err)
	recent, err := newTemporaryApplicationName(now.Add(-time.Hour))
	require.NoError(t, err)

	f := newFakeC8y(t)
	f.JSON("GET /application/applications", http.StatusOK, map[string]any{
		"applications": []any{
			map[string]any{"id": "1", "name": stale, "type": "MICROSERVICE"},
			map[string]any{"id": "2", "name": recent, "type": "MICROSERVICE"},
			map[string]any{"id": "3", "name": "tenant-sync", "type": "MICROSERVICE"},
		},
		"statistics": stats(),
	})
	f.Handle("DELETE /application/applications/1", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	s := newFakeSyncer(t, f)

	stdout, _ := captureStdio(t, func() {
		s.removeStaleTemporaryApplications(context.Background(), now)
	})
	assert.Len(t, f.Requests(http.MethodDelete, "/application/applications/1"), 1)
	assert.Empty(t, f.Requests(http.MethodDelete, "/application/applications/2"), "a concurrent run keeps its application")
	assert.Empty(t, f.Requests(http.MethodDelete, "/application/applications/3"), "a named application is never removed")
	assert.Contains(t, stdout, "Removed stale temporary credentials application")
}

// TestApplyReleasesCredentialsWhenASectionFails checks that the temporary
// application is deleted when the run fails after the credentials were
// provisioned
func TestApplyReleasesCredentialsWhenASectionFails(t *testing.T) {
	noServiceUserRetryDelay(t)
	f, state := newFakeServiceUsers(t, nil, nil)
	withTemporaryApplication(t, f, state)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t123"})
	s := newFakeSyncer(t, f)
	manifest := &Manifest{
		Targets:       &TargetsSpec{Tenants: []string{"t200"}},
		TenantOptions: []TenantOptionSpec{{Category: "c", Key: "k", Value: "v"}},
	}

	var err error
	captureStdio(t, func() {
		err = s.Apply(context.Background(), manifest, []string{SectionTenantOptions})
	})
	_ = err // the tenant options endpoints are not served by the fake
	assert.Len(t, f.Requests(http.MethodDelete, "/application/applications/100"), 1)
	assert.Empty(t, state.subscriptions)
}

// fakeAdminLogin accepts the admin login of t200 with the given password
// (the service users of the fake don't log in in these tests)
func fakeAdminLogin(f *fakeC8y, password string) {
	f.Handle("GET /user/currentUser", func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		if user == "t200/admin" && pass == password {
			writeJSON(w, http.StatusOK, map[string]any{"userName": "admin"})
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "security/Unauthorized"})
	})
}

func autoCredentials() *TargetsSpec {
	return &TargetsSpec{Credentials: &TargetCredentials{Mode: CredentialsModeAuto}}
}

func TestAutoCredentialsMixesAdminAndServiceUsers(t *testing.T) {
	noServiceUserRetryDelay(t)
	noTenantAdminRetryDelay(t)
	f, state := newFakeServiceUsers(t, nil, nil)
	withTemporaryApplication(t, f, state)
	fakeAdminLogin(f, "secret")
	s := newFakeSyncer(t, f)
	// t200 has a tenants entry with a known password, t300 has none
	s.tenantSpecs = []ChildTenantSpec{{ID: "t200", AdminName: "admin", AdminPass: "secret"}}
	targets := serviceUserTargets()

	var err error
	var release releaseCredentials
	stdout, _ := captureStdio(t, func() {
		release, err = s.resolveTargetCredentials(context.Background(), targets, autoCredentials(), sectionServiceUserRoles["common"])
	})
	require.NoError(t, err)
	require.NotNil(t, targets[0].Auth)
	assert.Equal(t, "admin", targets[0].Auth.Username, "the tenants entry's admin")
	assert.Equal(t, "secret", targets[0].Auth.Password)
	require.NotNil(t, targets[1].Auth)
	assert.Equal(t, "service_tenant-sync_t300_1", targets[1].Auth.Username, "a service user for the other tenant")
	assert.Empty(t, f.Requests(http.MethodPost, "/tenant/tenants/t200/applications"), "no service user where the admin logs in")
	assert.Contains(t, stdout, "t200: using the admin credentials of its tenants entry")

	require.NotNil(t, release)
	captureStdio(t, func() { err = release(context.Background()) })
	require.NoError(t, err)
	assert.Len(t, f.Requests(http.MethodDelete, "/application/applications/100"), 1)
}

func TestAutoCredentialsWithoutServiceUsers(t *testing.T) {
	noTenantAdminRetryDelay(t)
	f := newFakeC8y(t)
	fakeAdminLogin(f, "secret")
	s := newFakeSyncer(t, f)
	s.tenantSpecs = []ChildTenantSpec{{ID: "t200", AdminName: "admin", AdminPass: "secret"}}
	targets := []Target{{TenantID: "t123", Current: true}, {TenantID: "t200"}}

	var err error
	var release releaseCredentials
	captureStdio(t, func() {
		release, err = s.resolveTargetCredentials(context.Background(), targets, autoCredentials(), nil)
	})
	require.NoError(t, err)
	assert.Nil(t, release, "nothing to release")
	require.NotNil(t, targets[1].Auth)
	assert.Equal(t, "admin", targets[1].Auth.Username)
	assert.Empty(t, f.Requests(http.MethodPost, "/application/applications"), "no credentials application")
	assert.Empty(t, f.Requests(http.MethodGet, "/application/applications"), "no lookup of stale applications either")
}

func TestAutoCredentialsFallsBackWhenTheAdminLoginFails(t *testing.T) {
	noServiceUserRetryDelay(t)
	noTenantAdminRetryDelay(t)
	f, state := newFakeServiceUsers(t, nil, nil)
	withTemporaryApplication(t, f, state)
	fakeAdminLogin(f, "changed")
	s := newFakeSyncer(t, f)
	s.tenantSpecs = []ChildTenantSpec{
		{ID: "t200", AdminName: "admin", AdminPass: "secret"}, // password changed since
		{ID: "t300", AdminName: "admin", SendPasswordResetEmail: true},
	}
	targets := serviceUserTargets()

	var err error
	stdout, _ := captureStdio(t, func() {
		_, err = s.resolveTargetCredentials(context.Background(), targets, autoCredentials(), sectionServiceUserRoles["common"])
	})
	require.NoError(t, err)
	assert.Equal(t, "service_tenant-sync_t200_1", targets[0].Auth.Username)
	assert.Equal(t, "service_tenant-sync_t300_1", targets[1].Auth.Username)
	assert.Contains(t, stdout, "t200: using a service user, the admin credentials of its tenants entry can't be used: the admin credentials (admin) were rejected")
	assert.Contains(t, stdout, "t300: using a service user")
	assert.Len(t, f.Requests(http.MethodGet, "/user/currentUser"), 1, "one login attempt for an existing tenant, none without a password")
}

// TestApplySubscribesMicroservicesBeforeServiceUsers checks that the
// microservices are subscribed to a target before the credentials
// application: microservices define roles (e.g. ROLE_DEPLOYMENT_* of
// deployment-admin-api), and Cumulocity refuses to subscribe an application
// whose required roles the tenant does not have
func TestApplySubscribesMicroservicesBeforeServiceUsers(t *testing.T) {
	noServiceUserRetryDelay(t)
	f, state := newFakeServiceUsers(t, nil, nil)
	withTemporaryApplication(t, f, state)
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t123"})

	ms := fakeApp{ID: "500", Name: "deployment-admin-api", Type: "MICROSERVICE", Owner: "t123"}
	f.JSON("GET /application/applicationsByName/"+ms.Name, http.StatusOK, map[string]any{
		"applications": []map[string]any{ms.json(f.server.URL)},
		"statistics":   stats(),
	})
	f.JSON("GET /application/applications/"+ms.ID, http.StatusOK, ms.json(f.server.URL))
	// The SDK finds microservices by listing the applications; the
	// credentials application is created by name, so it needs no lookup
	f.JSON("GET /application/applications", http.StatusOK, map[string]any{
		"applications": []map[string]any{ms.json(f.server.URL)},
		"statistics":   stats(),
	})
	f.JSON("GET /tenant/tenants/t200/applications", http.StatusOK, map[string]any{"references": []any{}, "statistics": stats()})

	subscribeCredentials := f.handlers["POST /tenant/tenants/t200/applications"]
	microserviceSubscribed := false
	f.Handle("POST /tenant/tenants/t200/applications", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Application struct {
				Self string `json:"self"`
			} `json:"application"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		if strings.HasSuffix(body.Application.Self, "/"+ms.ID) {
			microserviceSubscribed = true
			writeJSON(w, http.StatusCreated, map[string]any{"application": ms.json(f.server.URL)})
			return
		}
		if !microserviceSubscribed {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"error":   "tenants/Invalid Data",
				"message": "Handling onSubscribe listener failed MicroserviceUserListener",
			})
			return
		}
		subscribeCredentials(w, r)
	})

	s := newFakeSyncer(t, f)
	manifest := &Manifest{
		Targets:       &TargetsSpec{Tenants: []string{"t200"}},
		Microservices: []MicroserviceSpec{{Name: ms.Name}},
	}

	var err error
	stdout, _ := captureStdio(t, func() {
		err = s.Apply(context.Background(), manifest, []string{SectionMicroservices})
	})
	require.NoError(t, err, stdout)
	assert.True(t, microserviceSubscribed)
	assert.Contains(t, stdout, "Subscribing microservices before creating the service users")

	subscribes := f.Requests(http.MethodPost, "/tenant/tenants/t200/applications")
	require.Len(t, subscribes, 2, "the microservice once (not again with the service user) and the credentials application")
	assert.Len(t, f.Requests(http.MethodDelete, "/application/applications/100"), 1, "the temporary application is released")
}
