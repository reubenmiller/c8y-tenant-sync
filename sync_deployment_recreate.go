package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/deploymentmanager/deployments"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/deploymentmanager/targetstates"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
)

// Some settings of a deployment can't be changed in place: its
// priorityResolution never, and its gate controller or gate configuration
// not while the API refuses it (e.g. while a step is active). recreateOn
// opts in to recreating the deployment under the same key instead: the
// devices keep polling the same key, but the rollout progress is reset.

// recreateStatus is the status of a recreated deployment until its versions
// are copied, so nothing is rolled out from a half copied deployment
const recreateStatus = "PAUSED"

// changedPublishedVersions returns, in the manifest's order, the published
// versions the manifest lists which differ from it. A published version
// can never change, so only recreating the deployment changes them.
func changedPublishedVersions(spec DeploymentSpec, existing map[string]jsonmodels.DeploymentTargetState) []string {
	var changed []string
	for _, version := range spec.Versions.Items {
		current, found := existing[version.Version]
		if version.Absent() || !found || current.Status() == targetStateDraft {
			continue
		}
		if len(deploymentVersionDiff(version, moduleSkeleton(version), current)) > 0 {
			changed = append(changed, version.Version)
		}
	}
	return changed
}

// recreatableChanges returns the changed settings which recreateOn lists
func recreatableChanges(spec DeploymentSpec, changes map[string]any) []string {
	var out []string
	for _, setting := range []string{"gateController", "gateConfiguration"} {
		if _, ok := changes[setting]; ok && spec.recreatesOn(setting) {
			out = append(out, setting)
		}
	}
	return out
}

// recreateHint suggests recreateOn for refused changes of settings which it
// could recreate the deployment for
func recreateHint(spec DeploymentSpec, changes map[string]any) string {
	var settings []string
	for _, setting := range []string{"gateController", "gateConfiguration"} {
		if _, ok := changes[setting]; ok && !spec.recreatesOn(setting) {
			settings = append(settings, setting)
		}
	}
	if len(settings) == 0 {
		return ""
	}
	return "add " + strings.Join(settings, " and ") + " to recreateOn to recreate the deployment when an update is refused"
}

// updateRefused reports whether the API refused an update for what it
// contains, as opposed to a revision conflict (412: the gate controller
// wrote at the same moment), access or availability
func updateRefused(err error) bool {
	return api.ErrHasStatus(err, 400, 409, 422)
}

// recreateDeployment deletes the deployment and creates it again under the
// same key with the manifest's settings (the settings the manifest leaves
// out are kept), copies its versions as they were stored and in their
// order, keeps its active version (unless activeVersion says otherwise)
// and then syncs the manifest's versions. The new deployment is paused
// until its versions are copied, and stays paused when copying failed.
func (s *Syncer) recreateDeployment(ctx context.Context, reader *api.Client, spec DeploymentSpec, current jsonmodels.Deployment, reason string) {
	oldVersions, oldOrder, err := listTargetStates(ctx, reader, spec.Key)
	if err != nil {
		s.record(SectionDeploymentManager, spec.Key, ActionFailed, "recreate ("+reason+")", fmt.Errorf("list the versions: %w", err))
		return
	}
	target := renamedDeploymentSpec(spec, current)
	finalStatus := cmp.Or(target.Status, "ACTIVE")

	// Absent versions are not copied, and in mode exact neither are the
	// versions which are not listed (they would be deleted right after),
	// except the active version and activeVersion, which are kept
	oldActive := current.ActiveTargetStateVersion()
	var copies, dropped []string
	for _, version := range oldOrder {
		switch {
		case slices.ContainsFunc(spec.Versions.Items, func(v DeploymentVersionSpec) bool { return v.Version == version && v.Absent() }):
		case spec.Versions.Exact() && !listedVersion(spec, version) && version != oldActive && version != spec.ActiveVersion:
			dropped = append(dropped, version)
		default:
			copies = append(copies, version)
		}
	}
	if target.ActiveVersion == "" && oldActive != "" && slices.Contains(copies, oldActive) {
		target.ActiveVersion = oldActive
	}
	// With recreateOn versions, the published versions which differ from
	// the manifest are created from it instead of copied. Their references
	// are resolved before anything is deleted, so a failure changes nothing.
	rebuilt := map[string]map[string]any{}
	var rebuiltNames []string
	if spec.recreatesOn("versions") {
		for _, version := range changedPublishedVersions(spec, oldVersions) {
			versionSpec := spec.Versions.Items[slices.IndexFunc(spec.Versions.Items, func(v DeploymentVersionSpec) bool { return v.Version == version })]
			modules, _, err := resolveModules(ctx, reader, versionSpec)
			if err != nil && !s.DryRun {
				s.record(SectionDeploymentManager, spec.Key, ActionFailed, "recreate ("+reason+"): nothing changed", fmt.Errorf("version %s: resolve repository references: %w", version, err))
				return
			}
			body := versionSpec.body(modules)
			// A published version stays published, and keeps its
			// description unless the manifest has one
			body["draft"] = false
			if _, ok := body["description"]; !ok && oldVersions[version].Description() != "" {
				body["description"] = oldVersions[version].Description()
			}
			rebuilt[version] = body
			rebuiltNames = append(rebuiltNames, version)
		}
	}
	var copied []string
	for _, version := range copies {
		if _, ok := rebuilt[version]; !ok {
			copied = append(copied, version)
		}
	}

	note := "recreated: " + reason
	var parts []string
	if len(copied) > 0 {
		parts = append(parts, fmt.Sprintf("copied %d version(s): %s", len(copied), strings.Join(copied, ", ")))
	}
	if len(rebuiltNames) > 0 {
		parts = append(parts, fmt.Sprintf("created %s from the manifest", strings.Join(rebuiltNames, ", ")))
	}
	if len(dropped) > 0 {
		parts = append(parts, fmt.Sprintf("dropped %d version(s) which are not listed: %s", len(dropped), strings.Join(dropped, ", ")))
	}
	if len(parts) > 0 {
		note += " (" + strings.Join(parts, "; ") + ")"
	}
	note += "; the rollout progress is reset"

	if s.DryRun {
		s.record(SectionDeploymentManager, spec.Key, ActionPlanned, "delete and create again: "+strings.TrimPrefix(note, "recreated: "), nil)
		planned := target
		planned.ActiveVersion = spec.ActiveVersion
		s.syncDeploymentVersions(ctx, reader, planned, nil, nil, "")
		s.recordDropped(spec.Key, dropped, ActionPlanned, "delete: not listed, mode exact")
		return
	}

	if result := s.Client.DeploymentManager.Deployments.Delete(ctx, spec.Key, deployments.DeleteOptions{}); result.Err != nil {
		s.record(SectionDeploymentManager, spec.Key, ActionFailed, "recreate ("+reason+"): delete", result.Err)
		return
	}
	s.recordDropped(spec.Key, dropped, ActionDeleted, "not listed, mode exact")
	// From here on the old deployment is gone: a failure says what is lost
	lost := func(from int) error {
		if from >= len(copies) {
			return nil
		}
		return fmt.Errorf("versions not copied: %s (the next run creates the versions the manifest lists)", strings.Join(copies[from:], ", "))
	}

	created := s.Client.DeploymentManager.Deployments.Create(ctx, deployments.CreateOptions{Body: deploymentCreateBody(target)})
	if created.Err != nil {
		s.record(SectionDeploymentManager, spec.Key, ActionFailed, "recreate ("+reason+"): deleted, but creating it again failed",
			joinErrs(created.Err, lost(0)))
		return
	}
	if result := s.Client.DeploymentManager.Deployments.Update(ctx, spec.Key, deployments.UpdateOptions{Body: map[string]any{
		"status": recreateStatus, "statusReason": "recreated by tenant-sync: copying its versions",
	}}); result.Err != nil {
		s.record(SectionDeploymentManager, spec.Key, ActionFailed, "recreate ("+reason+"): pause the new deployment", joinErrs(result.Err, lost(0)))
		return
	}

	active := ""
	for i, version := range copies {
		state := oldVersions[version]
		body, fromManifest := rebuilt[version]
		if !fromManifest {
			body = map[string]any{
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
		}
		if result := s.Client.DeploymentManager.TargetStates.Create(ctx, spec.Key, targetstates.CreateOptions{Body: body}); result.Err != nil {
			s.record(SectionDeploymentManager, spec.Key, ActionFailed, "recreate ("+reason+"): copy version "+version+"; the deployment is left "+recreateStatus+" (set its status once it is complete)",
				joinErrs(result.Err, lost(i)))
			return
		}
		if state.Status() != targetStateDraft {
			active = version
		}
	}
	s.record(SectionDeploymentManager, spec.Key, ActionUpdated, note, nil)

	existing, order, err := listTargetStates(ctx, reader, spec.Key)
	if err != nil {
		s.record(SectionDeploymentManager, spec.Key+"/versions", ActionFailed, "list versions", err)
		return
	}
	s.syncDeploymentVersions(ctx, reader, target, existing, order, active)

	// The copies are complete, so the rollout resumes with the status the
	// deployment had (or the manifest's). A version of the manifest which
	// failed above is reported on its own and fails the same way without
	// the recreate, so it doesn't keep the deployment paused.
	// Also when it stays paused: the status reason is the old one again
	body := map[string]any{"status": finalStatus}
	if target.StatusReason != nil {
		body["statusReason"] = *target.StatusReason
	} else {
		body["statusReason"] = ""
	}
	if result := s.Client.DeploymentManager.Deployments.Update(ctx, spec.Key, deployments.UpdateOptions{Body: body}); result.Err != nil {
		s.record(SectionDeploymentManager, spec.Key+"/status", ActionFailed, "set status "+finalStatus+" after recreating it", result.Err)
	}
}

// recordDropped reports the versions a recreate does not copy because they
// are not listed in mode exact
func (s *Syncer) recordDropped(key string, versions []string, action Action, detail string) {
	for _, version := range versions {
		s.record(SectionDeploymentManager, key+"@"+version, action, detail, nil)
	}
}

// joinErrs joins an error with an optional note
func joinErrs(err, note error) error {
	if note == nil {
		return err
	}
	return fmt.Errorf("%w; %s", err, note)
}
