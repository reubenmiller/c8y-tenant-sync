package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/core"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/currenttenant"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
	"github.com/tidwall/gjson"
)

// subscribedApplication is an application a tenant is subscribed to
type subscribedApplication struct {
	ID          string
	Name        string
	Type        string
	OwnerTenant string
}

// subscriptions are the applications a tenant is subscribed to
type subscriptions []subscribedApplication

// find returns the subscription of the application, matching the name and,
// when given, the application type
func (s subscriptions) find(name, appType string) (subscribedApplication, bool) {
	for _, app := range s {
		if app.Name == name && (appType == "" || strings.EqualFold(app.Type, appType)) {
			return app, true
		}
	}
	return subscribedApplication{}, false
}

// findOwned returns the subscription of the application owned by the owner
// tenant, matching the name and, when given, the application type
func (s subscriptions) findOwned(name, appType, owner string) (subscribedApplication, bool) {
	for _, app := range s {
		if app.Name == name && app.OwnerTenant == owner && (appType == "" || strings.EqualFold(app.Type, appType)) {
			return app, true
		}
	}
	return subscribedApplication{}, false
}

func subscribedFromApplication(app jsonmodels.Application) subscribedApplication {
	return subscribedApplication{
		ID:          app.ID(),
		Name:        app.Name(),
		Type:        app.Type(),
		OwnerTenant: app.Get("owner.tenant.id").String(),
	}
}

// tenantSubscriptions lists the applications the target tenant is subscribed
// to. The current tenant uses the current tenant API (the same as
// "c8y currenttenant listApplications"); other tenants are read from the
// parent tenant. The list is fetched once per tenant and run. When it can't be
// read, ok is false and the subscription state is treated as unknown.
func (s *Syncer) tenantSubscriptions(ctx context.Context, tenantID string, current bool) (subs subscriptions, known bool) {
	// Targets which need the list at the same time wait for one read
	st := s.state()
	st.once("subscriptions\x00"+tenantID, func() bool {
		subs, known = st.root.subscriptionCache[tenantID]
		return known
	}, func() {
		subs, known = s.readSubscriptions(ctx, tenantID, current)
	})
	return subs, known
}

// readSubscriptions is tenantSubscriptions for a tenant whose subscriptions
// are not cached: it reads and caches them
func (s *Syncer) readSubscriptions(ctx context.Context, tenantID string, current bool) (subscriptions, bool) {
	var subs subscriptions
	if current {
		// The same request as "c8y currenttenant listApplications"
		result := s.Client.Tenants.Current.ListApplications(ctx)
		for app, err := range result.Items() {
			if err != nil {
				slog.Debug("Could not list the subscribed applications of the current tenant", "err", err)
				return nil, false
			}
			subs = append(subs, subscribedFromApplication(app))
		}
	} else {
		result := s.Client.Tenants.ListApplicationReferences(ctx, tenantID, tenants.ListApplicationReferencesOptions{
			PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
		})
		for ref, err := range result.Items() {
			if err != nil {
				slog.Debug("Could not list the subscribed applications", "tenant", tenantID, "err", err)
				return nil, false
			}
			subs = append(subs, subscribedFromApplication(ref.Application()))
		}
	}

	s.cacheSubscriptions(tenantID, subs)
	return subs, true
}

// cacheSubscriptions caches the subscribed applications of a tenant
func (s *Syncer) cacheSubscriptions(tenantID string, subs subscriptions) {
	s.locked(func(root *Syncer) {
		if root.subscriptionCache == nil {
			root.subscriptionCache = map[string]subscriptions{}
		}
		root.subscriptionCache[tenantID] = subs
	})
}

// subscriptionsFromCurrentTenant reads the subscriptions from the
// applications.references of a current tenant response
func subscriptionsFromCurrentTenant(references []gjson.Result) subscriptions {
	subs := subscriptions{}
	for _, ref := range references {
		subs = append(subs, subscribedFromApplication(jsonmodels.NewApplication([]byte(ref.Get("application").Raw))))
	}
	return subs
}

// baseTenant returns the tenant of the credentials running the sync (empty
// when it can't be read, e.g. in a dry run without a session)
func (s *Syncer) baseTenant(ctx context.Context) (tenantID string) {
	// Targets which need it at the same time wait for one read
	st := s.state()
	st.once("baseTenant", func() bool {
		tenantID = st.root.baseTenantID
		return tenantID != ""
	}, func() {
		client := s.readClient()
		if client == nil {
			return
		}
		if tenant := client.Tenants.Current.Get(ctx, currenttenant.GetOptions{}); tenant.Err == nil {
			tenantID = tenant.Data.Name()
			s.setBaseTenant(tenantID)
		}
	})
	return tenantID
}

// foreignOwnerSkip reports whether a failed (un)subscription is skipped: the
// request was denied (403) and the application is owned by a tenant which is
// neither the target tenant nor the tenant running the sync. Such
// subscriptions can only be changed by the owner tenant (e.g. "management"
// for the built-in microservices).
func (s *Syncer) foreignOwnerSkip(ctx context.Context, err error, owner, tenantID, action string) (string, bool) {
	if !core.ErrHasStatus(err, http.StatusForbidden) || owner == "" || owner == tenantID {
		return "", false
	}
	if base := s.baseTenant(ctx); base == "" || owner == base {
		return "", false
	}
	return fmt.Sprintf("%s denied: the application is owned by tenant %s; %s it from tenant %s (e.g. with a targets section selecting %s)",
		action, owner, action, owner, tenantID), true
}
