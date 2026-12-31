package main

import (
	"context"
	"fmt"

	"github.com/invopop/jsonschema"
	"gopkg.in/yaml.v3"
)

// Subscription is the desired subscription state of a microservice: true,
// false or auto
type Subscription string

const (
	SubscriptionTrue  Subscription = "true"
	SubscriptionFalse Subscription = "false"
	// SubscriptionAuto subscribes the target tenant, except the management
	// tenant when it is only the target because no targets are given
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
		Description: "Desired subscription state (defaults to true when omitted). false unsubscribes the microservice from the target tenant. auto subscribes the target tenant, except the management tenant when it is not selected as a target: the source is then only uploaded. It never unsubscribes",
		AnyOf: []*jsonschema.Schema{
			{Type: "boolean"},
			{Type: "string", Enum: []any{string(SubscriptionAuto)}},
		},
	}
}

// leavesManagementTenant reports whether the entry leaves the subscription
// of the target as it is: with subscribed: auto, the management tenant is
// only subscribed when the targets select it. known is false when the tenant
// of the session could not be read.
func (s *Syncer) leavesManagementTenant(ctx context.Context, entry appEntry) (leave, known bool) {
	if !entry.autoSubscribe {
		return false, true
	}
	if s.activeTarget != nil && (!s.activeTarget.Current || s.activeTarget.Selected) {
		return false, true
	}
	tenantID := s.baseTenant(ctx)
	return tenantID == ManagementTenant, tenantID != ""
}

// plannedSubscription describes in a dry run what subscribed: auto does with
// the subscription of the target
func (s *Syncer) plannedSubscription(ctx context.Context, entry appEntry) (detail string, leave bool) {
	leave, known := s.leavesManagementTenant(ctx, entry)
	switch {
	case leave:
		return "leave the subscription of the management tenant as it is (subscribed: auto; use --target to subscribe a tenant)", true
	case !known:
		return "subscribe (subscribed: auto; not when the session's tenant is management, which could not be read)", false
	default:
		return "subscribe", false
	}
}

// recordNotSubscribed records that subscribed: auto left the management
// tenant unsubscribed
func (s *Syncer) recordNotSubscribed(entry appEntry) {
	s.record(entry.section, entry.name, ActionSkipped, "the management tenant is not subscribed (subscribed: auto); use --target to subscribe a tenant", nil)
}
