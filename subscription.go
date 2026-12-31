package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/invopop/jsonschema"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/currenttenant"
	"gopkg.in/yaml.v3"
)

// Subscription is the desired subscription state of a microservice: true,
// false or auto
type Subscription string

const (
	SubscriptionTrue  Subscription = "true"
	SubscriptionFalse Subscription = "false"
	// SubscriptionAuto subscribes the target tenant, except a tenant which can
	// have subtenants when it is only the target because no targets are given
	SubscriptionAuto Subscription = "auto"
)

// UnmarshalYAML accepts a boolean or auto
func (s *Subscription) UnmarshalYAML(node *yaml.Node) error {
	var subscribed bool
	switch {
	case node.Decode(&subscribed) == nil:
		*s = SubscriptionFalse
		if subscribed {
			*s = SubscriptionTrue
		}
	case node.Kind == yaml.ScalarNode && node.Value == string(SubscriptionAuto):
		*s = SubscriptionAuto
	default:
		return fmt.Errorf("line %d: subscribed must be true, false or auto", node.Line)
	}
	return nil
}

// JSONSchema describes the state as a boolean or auto
func (Subscription) JSONSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Description: "Desired subscription state (defaults to true when omitted). false unsubscribes the microservice from the target tenant. auto subscribes the target tenant, except a tenant which can have subtenants (allowCreateTenants) when it is not selected as a target: the source is then only uploaded. It never unsubscribes",
		AnyOf: []*jsonschema.Schema{
			{Type: "boolean"},
			{Type: "string", Enum: []any{string(SubscriptionAuto)}},
		},
	}
}

// leavesParentTenant reports whether the entry leaves the subscription of the
// target as it is: with subscribed: auto, a tenant which can have subtenants
// is only subscribed when the targets select it. It fails when the tenant of
// the session can't be read.
func (s *Syncer) leavesParentTenant(ctx context.Context, entry appEntry) (bool, error) {
	if !entry.autoSubscribe {
		return false, nil
	}
	if s.activeTarget != nil && (!s.activeTarget.Current || s.activeTarget.Selected) {
		return false, nil
	}
	return s.canHaveSubtenants(ctx)
}

// canHaveSubtenants reports whether the tenant of the session is allowed to
// create subtenants. It is read once per run.
func (s *Syncer) canHaveSubtenants(ctx context.Context) (parent bool, err error) {
	st := s.state()
	st.once("canHaveSubtenants", func() bool {
		known := st.root.baseTenantIsParent
		parent = known != nil && *known
		return known != nil
	}, func() {
		client := s.readClient()
		if client == nil {
			err = errors.New("no session")
			return
		}
		tenant := client.Tenants.Current.Get(ctx, currenttenant.GetOptions{})
		if tenant.Err != nil {
			err = tenant.Err
			return
		}
		// The management tenant can always have subtenants
		parent = tenant.Data.Get("allowCreateTenants").Bool() || tenant.Data.Name() == ManagementTenant
		s.locked(func(root *Syncer) { root.baseTenantIsParent = &parent })
	})
	return parent, err
}

// plannedSubscription describes in a dry run what the entry does with the
// subscription of the target
func (s *Syncer) plannedSubscription(ctx context.Context, entry appEntry) (detail string, leave bool) {
	leave, err := s.leavesParentTenant(ctx, entry)
	switch {
	case err != nil:
		return "subscribe (subscribed: auto; not when the session's tenant can have subtenants, which could not be read)", false
	case leave:
		return "leave the subscription of the session's tenant as it is (subscribed: auto; it can have subtenants, use --target to subscribe a tenant)", true
	default:
		return "subscribe", false
	}
}

// recordNotSubscribed records that subscribed: auto left the tenant of the
// session unsubscribed
func (s *Syncer) recordNotSubscribed(entry appEntry, tenantID string) {
	s.record(entry.section, entry.name, ActionSkipped, fmt.Sprintf("tenant %s is not subscribed, since it can have subtenants (subscribed: auto); use --target to subscribe a tenant", tenantID), nil)
}
