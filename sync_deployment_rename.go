package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/deploymentmanager/deployments"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/deploymentmanager/targetstates"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
)

// A deployment key can not be changed: it identifies the deployment and
// names the c8y_Deployment_<key> fragments of its devices. renamedFrom
// "renames" a deployment by creating it under the new key with the
// settings and versions of the old one, and deleting the old one.

// renameSource returns the previous key whose deployment a deployment which
// does not exist yet is renamed from: none when no previous key exists, and
// an error when several do (it can not tell which one to carry over)
func renameSource(spec DeploymentSpec, existing map[string]jsonmodels.Deployment) (string, error) {
	var found []string
	for _, key := range spec.RenamedFrom {
		if _, ok := existing[key]; ok && !slices.Contains(found, key) {
			found = append(found, key)
		}
	}
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("deployments with several previous keys exist (%s): delete the ones which are no longer needed, or list only the key to rename from in renamedFrom", strings.Join(found, ", "))
	}
}

// renamedDeploymentSpec fills the settings the manifest leaves out with those of the
// deployment it is renamed from, so the rename keeps them: the gate
// configuration (without its progress), safety conditions, priority
// resolution, status and description. Declared settings win.
func renamedDeploymentSpec(spec DeploymentSpec, old jsonmodels.Deployment) DeploymentSpec {
	out := spec
	if out.Description == "" {
		out.Description = old.Description()
	}
	if out.PriorityResolution == nil {
		resolution := int(old.PriorityResolution())
		out.PriorityResolution = &resolution
	}
	if out.AllowClientSuppliedPriority == nil {
		allow := old.AllowClientSuppliedPriority()
		out.AllowClientSuppliedPriority = &allow
	}
	if out.GateConfiguration == nil {
		if config, ok := old.Get("gateConfiguration").Value().(map[string]any); ok && len(config) > 0 {
			out.GateConfiguration = withoutGateRuntimeFields(config).(map[string]any)
		}
	}
	if out.SafetyConditions == nil {
		out.SafetyConditions = safetyConditionsOf(old)
	}
	if out.Status == "" && old.Status() != "" && old.Status() != "ACTIVE" {
		out.Status = old.Status()
		if out.StatusReason == nil && old.StatusReason() != "" {
			reason := old.StatusReason()
			out.StatusReason = &reason
		}
	}
	return out
}

// safetyConditionsOf reads the safety conditions of a deployment
func safetyConditionsOf(item jsonmodels.Deployment) []DeploymentSafetyConditionSpec {
	var conditions []DeploymentSafetyConditionSpec
	for _, condition := range item.Get("safetyConditions").Array() {
		c := DeploymentSafetyConditionSpec{
			Type:   condition.Get("type").String(),
			Value:  condition.Get("value").Float(),
			Action: condition.Get("action").String(),
		}
		if enabled := condition.Get("enabled"); enabled.Exists() && !enabled.Bool() {
			disabled := false
			c.Enabled = &disabled
		}
		conditions = append(conditions, c)
	}
	return conditions
}

// listsVersion reports whether the manifest lists a version (present or
// absent): those are synced from the manifest, not copied
func listsVersion(spec DeploymentSpec, version string) bool {
	return slices.ContainsFunc(spec.Versions.Items, func(v DeploymentVersionSpec) bool { return v.Version == version })
}

// renameDeployment creates the deployment under its new key with the
// settings and the versions of the deployment under oldKey which the
// manifest leaves out, syncs the manifest's versions on top, makes the old
// active version active again (unless activeVersion says otherwise) and
// deletes the old deployment. Devices which poll the old key keep its
// fragments; they have to poll the new key to take part in the rollout.
func (s *Syncer) renameDeployment(ctx context.Context, reader *api.Client, spec DeploymentSpec, oldKey string, old jsonmodels.Deployment) {
	oldVersions, oldOrder, err := listTargetStates(ctx, reader, oldKey)
	if err != nil {
		s.record(SectionDeploymentManager, spec.Key, ActionFailed, "rename from "+oldKey, fmt.Errorf("list the versions of %s: %w", oldKey, err))
		return
	}
	var copies []string
	for _, version := range oldOrder {
		if !listsVersion(spec, version) {
			copies = append(copies, version)
		}
	}
	target := renamedDeploymentSpec(spec, old)
	oldActive := old.ActiveTargetStateVersion()
	if target.ActiveVersion == "" && oldActive != "" && (slices.Contains(copies, oldActive) || listedVersion(spec, oldActive)) {
		target.ActiveVersion = oldActive
	}
	note := fmt.Sprintf("renamed from %s", oldKey)
	if len(copies) > 0 {
		note += fmt.Sprintf(" (copied %d version(s): %s)", len(copies), strings.Join(copies, ", "))
	}
	devicesNote := fmt.Sprintf("devices which poll %s must poll %s to take part in the rollout", oldKey, spec.Key)

	if s.DryRun {
		if target.ActiveVersion != spec.ActiveVersion {
			note += "; " + target.ActiveVersion + " stays the active version"
		}
		s.record(SectionDeploymentManager, spec.Key, ActionPlanned, "create, "+note+"; "+devicesNote, nil)
		// Only the manifest's versions are planned: the copies do not
		// exist in a dry run
		planned := target
		planned.ActiveVersion = spec.ActiveVersion
		s.syncDeploymentVersions(ctx, reader, planned, nil, nil, "")
		s.record(SectionDeploymentManager, oldKey, ActionPlanned, "delete (renamed to "+spec.Key+")", nil)
		return
	}

	created := s.Client.DeploymentManager.Deployments.Create(ctx, deployments.CreateOptions{Body: deploymentCreateBody(target)})
	if created.Err != nil {
		s.record(SectionDeploymentManager, spec.Key, ActionFailed, "create (rename from "+oldKey+")", created.Err)
		return
	}
	if target.Status != "" && target.Status != created.Data.Status() {
		body := map[string]any{"status": target.Status}
		if target.StatusReason != nil {
			body["statusReason"] = *target.StatusReason
		}
		if result := s.Client.DeploymentManager.Deployments.Update(ctx, spec.Key, deployments.UpdateOptions{Body: body}); result.Err != nil {
			s.record(SectionDeploymentManager, spec.Key, ActionFailed, "set status "+target.Status+" (rename from "+oldKey+")", result.Err)
			return
		}
	}

	// The copies are what the old versions stored: their repository
	// references were resolved when they were created
	active := ""
	for _, version := range copies {
		state := oldVersions[version]
		body := map[string]any{
			"version": version,
			"modules": state.Get("modules").Value(),
			"draft":   state.Status() == targetStateDraft,
		}
		if body["modules"] == nil {
			body["modules"] = []any{}
		}
		if description := state.Description(); description != "" {
			body["description"] = description
		}
		result := s.Client.DeploymentManager.TargetStates.Create(ctx, spec.Key, targetstates.CreateOptions{Body: body})
		if result.Err != nil {
			s.record(SectionDeploymentManager, spec.Key, ActionFailed, "copy version "+version+" (rename from "+oldKey+")", result.Err)
			return
		}
		if state.Status() != targetStateDraft {
			active = version
		}
	}
	s.record(SectionDeploymentManager, spec.Key, ActionCreated, note+"; "+devicesNote, nil)

	existing, order, err := listTargetStates(ctx, reader, spec.Key)
	if err != nil {
		s.record(SectionDeploymentManager, spec.Key+"/versions", ActionFailed, "list versions", err)
		return
	}
	s.syncDeploymentVersions(ctx, reader, target, existing, order, active)

	// The old deployment is only deleted once the new one has everything
	if !s.hasFailures(SectionDeploymentManager, spec.Key) {
		s.deleteDeployment(ctx, DeploymentSpec{Key: oldKey}, true, "renamed to "+spec.Key)
	} else {
		s.record(SectionDeploymentManager, oldKey, ActionSkipped, "kept: the rename to "+spec.Key+" failed", nil)
	}
}

// hasFailures reports whether a result of the section for the deployment
// (or one of its versions) failed
func (s *Syncer) hasFailures(section, key string) bool {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	var tenant string
	if s.multiTarget && s.activeTarget != nil {
		tenant = s.activeTarget.Label()
	}
	for _, result := range st.root.Results {
		if result.Section != section || result.Action != ActionFailed || result.Tenant != tenant {
			continue
		}
		if result.Item == key || strings.HasPrefix(result.Item, key+"@") || strings.HasPrefix(result.Item, key+"/") {
			return true
		}
	}
	return false
}
