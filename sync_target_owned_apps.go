package main

import (
	"context"
	"fmt"
	"net/http"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/currenttenant"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/op"
)

// syncTargetOwnedApplications handles the applications with owner: target.
// Each target tenant gets its own copy: ctx carries the credentials of the
// target tenant, so the copy is created and uploaded in the target tenant,
// the target tenant subscribes to its copy and the extensions are installed
// into it.
func (s *Syncer) syncTargetOwnedApplications(ctx context.Context, specs []ApplicationSpec) error {
	if len(specs) == 0 {
		return nil
	}

	if s.DryRun {
		for _, spec := range specs {
			detail := "subscribe the application owned by the target tenant"
			if spec.Source != nil {
				detail = "create a copy owned by the target tenant if missing, upload the source when its version differs, then subscribe" + plannedApplicationIdentity(spec)
			}
			s.record(SectionApplications, spec.Name, ActionPlanned, detail, nil)
			if !spec.Extensions.IsZero() {
				s.syncOwnedApplicationExtensions(ctx, spec, "", s.targetKey("")+spec.Name)
			}
		}
		return nil
	}

	tenantID, err := s.targetTenantID(ctx)
	if err != nil {
		return err
	}

	// The extension catalog is the one of the target tenant: read it again
	// for every target and keep the catalog of the tenant running the sync
	saved := s.extensionCache
	s.extensionCache = nil
	defer func() { s.extensionCache = saved }()

	for _, spec := range specs {
		key := tenantID + "/" + spec.Name
		if spec.Source != nil {
			selfLink, ok := s.ensureOwnedHostedApplication(ctx, spec, tenantID, key)
			if !ok {
				if !spec.Extensions.IsZero() {
					s.syncOwnedApplicationExtensions(ctx, spec, tenantID, key)
				}
				continue
			}
			s.subscribeOwnApplication(ctx, spec, tenantID, selfLink)
		}
		if !spec.Extensions.IsZero() {
			s.syncOwnedApplicationExtensions(ctx, spec, tenantID, key)
		}
	}
	return nil
}

// targetKey is the prefix of cache keys for the active target
func (s *Syncer) targetKey(tenantID string) string {
	if tenantID == "" && s.activeTarget != nil {
		tenantID = s.activeTarget.Label()
	}
	return tenantID + "/"
}

// targetTenantID is the ID of the tenant of ctx (the active target)
func (s *Syncer) targetTenantID(ctx context.Context) (string, error) {
	if s.activeTarget != nil && s.activeTarget.TenantID != "" {
		return s.activeTarget.TenantID, nil
	}
	tenant := s.Client.Tenants.Current.Get(ctx, currenttenant.GetOptions{})
	if tenant.Err != nil {
		return "", fmt.Errorf("failed to get the target tenant: %w", tenant.Err)
	}
	tenantID := tenant.Data.Name()
	if s.activeTarget != nil {
		s.activeTarget.TenantID = tenantID
	}
	return tenantID, nil
}

// subscribeOwnApplication subscribes the tenant of ctx to the application
// which it owns, unless it is already subscribed to it
func (s *Syncer) subscribeOwnApplication(ctx context.Context, spec ApplicationSpec, tenantID, selfLink string) {
	result := s.Client.Tenants.Current.ListApplications(ctx)
	for app, err := range result.Items() {
		if err != nil {
			// Try to subscribe; a duplicate subscription is reported as such
			break
		}
		if app.Name() == spec.Name && app.Get("owner.tenant.id").String() == tenantID {
			s.record(SectionApplications, spec.Name, ActionUnchanged, "already subscribed", nil)
			return
		}
	}

	sub := s.Client.Applications.Subscribe(ctx, tenantID, selfLink)
	switch {
	case sub.Err != nil && sub.HTTPStatus != http.StatusConflict:
		s.record(SectionApplications, spec.Name, ActionFailed, "subscribe", subscriptionErrorHint(sub.Err, tenantID))
	case sub.Status == op.StatusDuplicate || sub.HTTPStatus == http.StatusConflict:
		s.record(SectionApplications, spec.Name, ActionUnchanged, "already subscribed", nil)
	default:
		s.record(SectionApplications, spec.Name, ActionUpdated, "subscribed", nil)
	}
}
