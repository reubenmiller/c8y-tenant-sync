package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func subscription(state Subscription) *Subscription { return &state }

// fakeManagementTenant is fakeMicroserviceTenant with the session in the
// management tenant, subscribed to the given applications
func fakeManagementTenant(t *testing.T, subscribed ...map[string]any) *fakeC8y {
	f := fakeMicroserviceTenant(t, subscribed...)
	refs := []any{}
	for _, app := range subscribed {
		refs = append(refs, map[string]any{"application": app})
	}
	f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{
		"name": ManagementTenant, "applications": map[string]any{"references": refs},
	})
	f.JSON("POST /tenant/tenants/management/applications", http.StatusCreated, map[string]any{})
	return f
}

func autoService(t *testing.T) MicroserviceSpec {
	return MicroserviceSpec{Name: "my-service", Subscribed: subscription(SubscriptionAuto), Source: &Source{Path: serviceZip(t, "my-service-1.1.0.zip")}}
}

func subscribeRequests(f *fakeC8y, tenantID string) int {
	return len(f.Requests(http.MethodPost, "/tenant/tenants/"+tenantID+"/applications"))
}

func TestLoadManifestMicroserviceSubscribed(t *testing.T) {
	manifest, err := LoadManifest(writeManifest(t, `
microservices:
  - name: omitted
  - name: "on"
    subscribed: true
  - name: "off"
    subscribed: false
  - name: auto
    subscribed: auto
`))
	require.NoError(t, err)
	require.Len(t, manifest.Microservices, 4)
	for i, want := range []struct{ subscribed, auto bool }{{true, false}, {true, false}, {false, false}, {true, true}} {
		ms := manifest.Microservices[i]
		assert.Equal(t, want.subscribed, ms.IsSubscribed(), ms.Name)
		assert.Equal(t, want.auto, ms.AutoSubscribed(), ms.Name)
	}

	_, err = LoadManifest(writeManifest(t, "microservices:\n  - name: a\n    subscribed: maybe\n"))
	assert.ErrorContains(t, err, "subscribed must be true, false or auto")
	_, err = LoadManifest(writeManifest(t, "applications:\n  - name: a\n    subscribed: auto\n"))
	assert.Error(t, err, "only microservices accept auto")
}

func TestAutoSubscriptionOfTheSessionsTenant(t *testing.T) {
	tests := []struct {
		name       string
		management bool
		targets    *TargetsSpec
		tenant     string
		subscribed bool
	}{
		{name: "management tenant without targets", management: true, tenant: ManagementTenant, subscribed: false},
		{name: "management tenant selected by ID", management: true, targets: &TargetsSpec{Tenants: []string{ManagementTenant}}, tenant: ManagementTenant, subscribed: true},
		{name: "management tenant selected with current", management: true, targets: &TargetsSpec{Current: boolPtr(true)}, tenant: ManagementTenant, subscribed: true},
		{name: "another tenant without targets", tenant: "t123", subscribed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := fakeMicroserviceTenant(t)
			if tt.management {
				f = fakeManagementTenant(t)
			}
			s := newFakeSyncer(t, f)
			s.Targets = tt.targets
			require.NoError(t, s.Apply(context.Background(), &Manifest{Microservices: []MicroserviceSpec{autoService(t)}}, nil))

			assert.Len(t, f.Requests(http.MethodPost, "/application/applications/50/binaries"), 1, "the source is uploaded")
			last := s.Results[len(s.Results)-1]
			if tt.subscribed {
				assert.Equal(t, 1, subscribeRequests(f, tt.tenant))
				assert.Equal(t, "subscribed", last.Detail)
				return
			}
			assert.Zero(t, subscribeRequests(f, tt.tenant))
			assert.Equal(t, ActionSkipped, last.Action)
			assert.Equal(t, "the management tenant is not subscribed (subscribed: auto); use --target to subscribe a tenant", last.Detail)
		})
	}
}

func TestAutoSubscriptionSubscribesAnotherTarget(t *testing.T) {
	f := fakeManagementTenant(t)
	s := newFakeSyncer(t, f)
	s.activeTarget = &Target{TenantID: "t123"}
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{autoService(t)}))

	assert.Equal(t, 1, subscribeRequests(f, "t123"))
	assert.Zero(t, subscribeRequests(f, ManagementTenant))
}

func TestAutoSubscriptionKeepsAnExistingSubscription(t *testing.T) {
	f := newFakeC8y(t)
	f = fakeManagementTenant(t, microservice(f.server.URL, map[string]any{
		"activeVersionId": "9", "manifest": map[string]any{"version": "1.0.0"},
	}))
	s := newFakeSyncer(t, f)
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{autoService(t)}))

	require.Len(t, s.Results, 2)
	assert.Equal(t, ActionUpdated, s.Results[0].Action, s.Results[0].Err)
	assert.Equal(t, "already subscribed", s.Results[1].Detail)
	assert.Empty(t, f.Requests(http.MethodDelete, "/tenant/tenants/management/applications/51"))
}

func TestAutoSubscriptionWithoutSource(t *testing.T) {
	f := fakeManagementTenant(t)
	s := newFakeSyncer(t, f)
	require.NoError(t, s.SyncMicroservices(context.Background(), []MicroserviceSpec{{Name: "my-service", Subscribed: subscription(SubscriptionAuto)}}))

	assert.Equal(t, ActionSkipped, resultFor(t, s, SectionMicroservices).Action)
	assert.Zero(t, subscribeRequests(f, ManagementTenant))
}

func TestAutoSubscriptionDryRun(t *testing.T) {
	const upload = "create/upload if missing, then "
	const leave = "leave the subscription of the management tenant as it is (subscribed: auto; use --target to subscribe a tenant)"
	tests := []struct {
		name    string
		tenant  func(*testing.T) *fakeC8y
		targets *TargetsSpec
		want    string
	}{
		{name: "management tenant without targets", tenant: func(t *testing.T) *fakeC8y { return fakeManagementTenant(t) }, want: upload + leave},
		{name: "management tenant with a target", tenant: func(t *testing.T) *fakeC8y { return fakeManagementTenant(t) }, targets: &TargetsSpec{Tenants: []string{"t123"}}, want: upload + "subscribe; after an upload, wait until ready (deferred, timeout 5m)"},
		{name: "another tenant", tenant: func(t *testing.T) *fakeC8y { return fakeMicroserviceTenant(t) }, want: upload + "subscribe; after an upload, wait until ready (deferred, timeout 5m)"},
		{name: "without a session", want: upload + "subscribe (subscribed: auto; not when the session's tenant is management, which could not be read); after an upload, wait until ready (deferred, timeout 5m)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Syncer{DryRun: true, WaitMode: WaitModeDeferred, Targets: tt.targets, Resolver: NewSourceResolver(t.TempDir(), t.TempDir(), true)}
			if tt.tenant != nil {
				s.DryRunReader = tt.tenant(t).Client()
			}
			manifest := &Manifest{Microservices: []MicroserviceSpec{autoService(t)}}
			require.True(t, dryRunReadsTenant(manifest, nil))
			require.NoError(t, s.Apply(context.Background(), manifest, nil))
			assert.Equal(t, tt.want, resultFor(t, s, SectionMicroservices).Detail)
		})
	}
}
