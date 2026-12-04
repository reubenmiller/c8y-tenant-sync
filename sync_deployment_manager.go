package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/deploymentmanager/deployments"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/deploymentmanager/targetstates"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
	"github.com/tidwall/gjson"
)

// Page sizes of the Deployment Manager lists (the maximum of each API)
const (
	deploymentPageSize  = 2000
	targetStatePageSize = 200
)

// Target state statuses
const (
	targetStateDraft     = "DRAFT"
	targetStatePublished = "PUBLISHED"
)

// SyncDeploymentManager ensures the deployments of the Deployment Manager
// exist with their settings and versions, or (state absent) that they do not
// exist. A deployment is matched by key and a version by its version within
// the deployment; deployments which are not listed are never changed.
//
// The Deployment Manager is in private preview: the tenant must be subscribed
// to the deployment-admin-api microservice. When its API can not be reached
// every deployment fails with a hint instead of the run failing.
//
// A dry run compares with the tenant when it can read it, and otherwise
// lists the planned changes.
func (s *Syncer) SyncDeploymentManager(ctx context.Context, spec *DeploymentManagerSpec) error {
	if !spec.active() {
		return nil
	}
	fmt.Fprintf(s.output(), "🧪 %s: %s\n", SectionDeploymentManager, deploymentManagerPreviewNote)

	reader := s.readClient()
	if reader == nil {
		for _, deployment := range spec.Deployments.Items {
			detail := "ensure deployment"
			if deployment.Absent() {
				detail = "delete if it exists"
			}
			s.record(SectionDeploymentManager, deployment.Key, ActionPlanned, detail+spec.Deployments.describeMode("deployments"), nil)
		}
		if spec.Deployments.Exact() && spec.Deployments.Len() == 0 {
			s.record(SectionDeploymentManager, "deployments", ActionPlanned, "mode exact: delete every deployment", nil)
		}
		return nil
	}

	existing, err := listDeployments(ctx, reader)
	if err != nil {
		err = deploymentManagerUnavailable(err)
		for _, deployment := range spec.Deployments.Items {
			s.record(SectionDeploymentManager, deployment.Key, ActionFailed, "list deployments", err)
		}
		if spec.Deployments.Len() == 0 {
			s.record(SectionDeploymentManager, "deployments", ActionFailed, "list deployments", err)
		}
		return nil
	}

	listed := map[string]bool{}
	for _, deployment := range spec.Deployments.Items {
		listed[deployment.Key] = true
		current, found := existing[deployment.Key]
		if deployment.Absent() {
			s.deleteDeployment(ctx, deployment, found, "")
			continue
		}
		// Previous keys are handled here, not by mode exact
		for _, previous := range deployment.RenamedFrom {
			listed[previous] = true
		}
		if !found {
			oldKey, err := renameSource(deployment, existing)
			switch {
			case err != nil:
				s.record(SectionDeploymentManager, deployment.Key, ActionFailed, "renamedFrom", err)
			case oldKey != "":
				s.renameDeployment(ctx, reader, deployment, oldKey, existing[oldKey])
			default:
				s.createDeployment(ctx, reader, deployment)
			}
			continue
		}
		s.updateDeployment(ctx, reader, deployment, current)
		// The deployment exists under its key already (e.g. it was created
		// again by hand): the deployments under its previous keys go
		for _, previous := range deployment.RenamedFrom {
			if _, ok := existing[previous]; ok {
				s.deleteDeployment(ctx, DeploymentSpec{Key: previous}, true, "renamed to "+deployment.Key+", which exists already")
			}
		}
	}

	// mode exact: the deployments which are not listed are deleted, with
	// all their versions, once the listed ones are synced
	if spec.Deployments.Exact() {
		for _, key := range slices.Sorted(maps.Keys(existing)) {
			if !listed[key] {
				s.deleteDeployment(ctx, DeploymentSpec{Key: key, State: DeploymentStateAbsent}, true, "not listed, mode exact")
			}
		}
	}
	return nil
}

// deploymentManagerUnavailable explains a failure to reach the Deployment
// Manager API, which is usually a tenant that is not subscribed to it
func deploymentManagerUnavailable(err error) error {
	if api.ErrHasStatus(err, 403, 404) {
		return fmt.Errorf("%w (the Deployment Manager is in private preview: is the tenant subscribed to the deployment-admin-api microservice, and does the user have the ROLE_DEPLOYMENT_DEPLOYMENTS_* roles?)", err)
	}
	return err
}

// listDeployments reads the deployments of the tenant by key
func listDeployments(ctx context.Context, client *api.Client) (map[string]jsonmodels.Deployment, error) {
	items := map[string]jsonmodels.Deployment{}
	iterator := client.DeploymentManager.Deployments.ListAll(ctx, deployments.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: deploymentPageSize},
	})
	for item, err := range iterator.Items() {
		if err != nil {
			return nil, err
		}
		items[item.Key()] = item
	}
	return items, nil
}

// listTargetStates reads the versions of a deployment by version, and their
// order of creation
func listTargetStates(ctx context.Context, client *api.Client, key string) (map[string]jsonmodels.DeploymentTargetState, []string, error) {
	items := map[string]jsonmodels.DeploymentTargetState{}
	var order []string
	iterator := client.DeploymentManager.TargetStates.ListAll(ctx, key, targetstates.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: targetStatePageSize},
	})
	for item, err := range iterator.Items() {
		if err != nil {
			return nil, nil, err
		}
		items[item.Version()] = item
		order = append(order, item.Version())
	}
	return items, order, nil
}

// deleteDeployment deletes a deployment with state absent (and with it all
// its versions) if it exists
func (s *Syncer) deleteDeployment(ctx context.Context, spec DeploymentSpec, found bool, reason string) {
	if !found {
		s.record(SectionDeploymentManager, spec.Key, ActionUnchanged, "absent", nil)
		return
	}
	if s.DryRun {
		s.record(SectionDeploymentManager, spec.Key, ActionPlanned, joinDetail(reason, "delete (with all its versions)"), nil)
		return
	}
	result := s.Client.DeploymentManager.Deployments.Delete(ctx, spec.Key, deployments.DeleteOptions{})
	if result.Err != nil {
		s.record(SectionDeploymentManager, spec.Key, ActionFailed, "delete deployment", result.Err)
		return
	}
	s.record(SectionDeploymentManager, spec.Key, ActionDeleted, reason, nil)
}

// joinDetail joins the non-empty parts of a result detail
func joinDetail(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), ": ")
}

// createDeployment creates a deployment and its versions
func (s *Syncer) createDeployment(ctx context.Context, reader *api.Client, spec DeploymentSpec) {
	if s.DryRun {
		s.record(SectionDeploymentManager, spec.Key, ActionPlanned, "create", nil)
		s.syncDeploymentVersions(ctx, reader, spec, nil, nil, "")
		return
	}
	created := s.Client.DeploymentManager.Deployments.Create(ctx, deployments.CreateOptions{Body: deploymentCreateBody(spec)})
	if created.Err != nil {
		s.record(SectionDeploymentManager, spec.Key, ActionFailed, "create deployment", created.Err)
		return
	}
	s.record(SectionDeploymentManager, spec.Key, ActionCreated, "", nil)

	// A new deployment is ACTIVE: another status is set once it exists
	if spec.Status != "" && spec.Status != created.Data.Status() {
		body := map[string]any{"status": spec.Status}
		if spec.StatusReason != nil {
			body["statusReason"] = *spec.StatusReason
		}
		result := s.Client.DeploymentManager.Deployments.Update(ctx, spec.Key, deployments.UpdateOptions{Body: body})
		if result.Err != nil {
			s.record(SectionDeploymentManager, spec.Key, ActionFailed, "set status "+spec.Status, result.Err)
			return
		}
	}
	s.syncDeploymentVersions(ctx, reader, spec, nil, nil, "")
}

// deploymentCreateBody is the body of a new deployment
func deploymentCreateBody(spec DeploymentSpec) map[string]any {
	body := map[string]any{
		"key":            spec.Key,
		"name":           spec.Name,
		"gateController": spec.GateController,
	}
	if spec.Description != "" {
		body["description"] = spec.Description
	}
	if spec.PriorityResolution != nil {
		body["priorityResolution"] = *spec.PriorityResolution
	}
	if spec.AllowClientSuppliedPriority != nil {
		body["allowClientSuppliedPriority"] = *spec.AllowClientSuppliedPriority
	}
	if spec.GateConfiguration != nil {
		body["gateConfiguration"] = spec.gateConfigurationFor(spec.creationResolution())
	}
	if spec.SafetyConditions != nil {
		body["safetyConditions"] = safetyConditionsBody(spec.SafetyConditions)
	}
	return body
}

// safetyConditionsBody is the safetyConditions of a deployment body
func safetyConditionsBody(conditions []DeploymentSafetyConditionSpec) []any {
	out := make([]any, 0, len(conditions))
	for _, condition := range conditions {
		out = append(out, condition.body())
	}
	return out
}

// updateDeployment updates the settings of an existing deployment which
// differ from the manifest, then syncs its versions
func (s *Syncer) updateDeployment(ctx context.Context, reader *api.Client, spec DeploymentSpec, current jsonmodels.Deployment) {
	if spec.PriorityResolution != nil && int64(*spec.PriorityResolution) != current.PriorityResolution() {
		reason := fmt.Sprintf("priorityResolution %d -> %d", current.PriorityResolution(), *spec.PriorityResolution)
		if spec.recreatesOn("priorityResolution") {
			s.recreateDeployment(ctx, reader, spec, current, reason)
			return
		}
		s.record(SectionDeploymentManager, spec.Key, ActionFailed, "priorityResolution",
			fmt.Errorf("priorityResolution is %d and can not be changed after the deployment is created (the manifest has %d): add priorityResolution to recreateOn to recreate the deployment, delete and recreate it, or remove priorityResolution from the manifest",
				current.PriorityResolution(), *spec.PriorityResolution))
		return
	}
	if spec.recreatesOn("versions") {
		existing, _, err := listTargetStates(ctx, reader, spec.Key)
		if err != nil {
			s.record(SectionDeploymentManager, spec.Key+"/versions", ActionFailed, "list versions", err)
			return
		}
		if changed := changedPublishedVersions(spec, existing); len(changed) > 0 {
			s.recreateDeployment(ctx, reader, spec, current, fmt.Sprintf("published version(s) %s differ from the manifest", strings.Join(changed, ", ")))
			return
		}
	}

	changes := deploymentDiff(spec, current)
	if len(changes) == 0 {
		s.record(SectionDeploymentManager, spec.Key, ActionUnchanged, "", nil)
	} else {
		names := slices.Sorted(maps.Keys(changes))
		detail := "update " + strings.Join(names, ", ")
		recreatable := recreatableChanges(spec, changes)
		if s.DryRun {
			if len(recreatable) > 0 {
				detail += " (recreated if the API refuses " + strings.Join(recreatable, ", ") + ": recreateOn)"
			}
			s.record(SectionDeploymentManager, spec.Key, ActionPlanned, detail, nil)
		} else {
			opts := deployments.UpdateOptions{Body: changes}
			if _, ok := changes["gateConfiguration"]; ok {
				// Only replace the configuration the gate controller had
				// when the deployment was read
				opts.IfMatch = strconv.FormatInt(current.GateConfigurationRevision(), 10)
			}
			result := s.Client.DeploymentManager.Deployments.Update(ctx, spec.Key, opts)
			if result.Err != nil && len(recreatable) > 0 && updateRefused(result.Err) {
				s.recreateDeployment(ctx, reader, spec, current, fmt.Sprintf("the API refused to update %s in place: %s", strings.Join(recreatable, ", "), result.Err))
				return
			}
			if result.Err != nil {
				if hint := recreateHint(spec, changes); hint != "" && updateRefused(result.Err) {
					result.Err = fmt.Errorf("%w (%s)", result.Err, hint)
				}
				s.record(SectionDeploymentManager, spec.Key, ActionFailed, detail, result.Err)
				return
			}
			s.record(SectionDeploymentManager, spec.Key, ActionUpdated, "updated "+strings.Join(names, ", "), nil)
		}
	}

	existing, order, err := listTargetStates(ctx, reader, spec.Key)
	if err != nil {
		s.record(SectionDeploymentManager, spec.Key+"/versions", ActionFailed, "list versions", err)
		return
	}
	s.syncDeploymentVersions(ctx, reader, spec, existing, order, current.ActiveTargetStateVersion())
}

// deploymentDiff returns the fields of an existing deployment which differ
// from the manifest. Only fields set in the manifest are managed. The gate
// configuration counts as unchanged when the stored one contains the
// declared values (the gate controller adds its progress to it).
func deploymentDiff(spec DeploymentSpec, current jsonmodels.Deployment) map[string]any {
	changes := map[string]any{}
	if spec.Name != "" && spec.Name != current.Name() {
		changes["name"] = spec.Name
	}
	if spec.Description != "" && spec.Description != current.Description() {
		changes["description"] = spec.Description
	}
	if spec.GateController != "" && spec.GateController != current.GateController() {
		changes["gateController"] = spec.GateController
	}
	if spec.AllowClientSuppliedPriority != nil && *spec.AllowClientSuppliedPriority != current.AllowClientSuppliedPriority() {
		changes["allowClientSuppliedPriority"] = *spec.AllowClientSuppliedPriority
	}
	if spec.Status != "" && spec.Status != current.Status() {
		changes["status"] = spec.Status
	}
	if spec.StatusReason != nil && *spec.StatusReason != current.StatusReason() {
		changes["statusReason"] = *spec.StatusReason
	}
	if spec.GateConfiguration != nil {
		// Percentages are converted with the deployment's resolution,
		// which never changes after it is created
		desired := spec.gateConfigurationFor(current.PriorityResolution())
		stored := current.Get("gateConfiguration")
		if !stored.Exists() || !jsonSubset(desired, stored.Raw) {
			changes["gateConfiguration"] = desired
		}
	}
	if spec.SafetyConditions != nil {
		desired := safetyConditionsBody(spec.SafetyConditions)
		if !jsonEqualOr(desired, current.Get("safetyConditions").Raw, "[]") {
			changes["safetyConditions"] = desired
		}
	}
	return changes
}

// syncDeploymentVersions creates, updates, publishes and deletes the
// versions of a deployment. existing are the versions in the tenant (nil for
// a new deployment), order their order of creation and active the version
// which is rolled out.
//
// The versions are created and updated first, then activeVersion is applied
// and the versions are deleted last, so a version which is rolled back from
// (or replaced) in the same run is no longer active when it is deleted.
func (s *Syncer) syncDeploymentVersions(ctx context.Context, reader *api.Client, spec DeploymentSpec, existing map[string]jsonmodels.DeploymentTargetState, order []string, active string) {
	listed := map[string]bool{}
	// notCreated holds the versions this run failed to create
	notCreated := map[string]bool{}
	for _, version := range spec.Versions.Items {
		listed[version.Version] = true
		item := spec.Key + "@" + version.Version
		current, found := existing[version.Version]
		switch {
		case version.Absent():
			// deleted below
		case !found:
			created := s.createDeploymentVersion(ctx, reader, spec.Key, version)
			if !created {
				notCreated[version.Version] = true
			} else if !version.Draft {
				active = version.Version
			}
		default:
			if s.updateDeploymentVersion(ctx, reader, item, spec.Key, version, current) && !version.Draft {
				active = version.Version
			}
		}
	}

	if spec.ActiveVersion != "" {
		active = s.ensureActiveVersion(ctx, reader, spec, existing, active, notCreated)
	}

	for _, version := range spec.Versions.Items {
		if version.Absent() {
			_, found := existing[version.Version]
			s.deleteDeploymentVersion(ctx, spec.Key, version.Version, found, active)
		}
	}
	if spec.Versions.Exact() {
		for _, version := range order {
			if listed[version] {
				continue
			}
			if version == active {
				s.record(SectionDeploymentManager, spec.Key+"@"+version, ActionSkipped, "not listed, but kept: it is the active version", nil)
				continue
			}
			s.deleteDeploymentVersion(ctx, spec.Key, version, true, active)
		}
	}
}

// createDeploymentVersion creates a version (published unless it is a
// draft) and reports whether it was created
func (s *Syncer) createDeploymentVersion(ctx context.Context, reader *api.Client, key string, version DeploymentVersionSpec) bool {
	item := key + "@" + version.Version
	detail := "published (becomes the active version)"
	if version.Draft {
		detail = "draft"
	}
	// Repository references are resolved now: once the version is published
	// it never changes
	modules, refs, err := resolveModules(ctx, reader, version)
	if err != nil {
		if s.DryRun {
			// The items may be synced by the repository sections of the
			// same manifest, which a dry run does not create
			s.record(SectionDeploymentManager, item, ActionPlanned, "create "+detail+"; "+unresolvedInDryRun(err), nil)
			return true
		}
		s.record(SectionDeploymentManager, item, ActionFailed, "resolve repository references", err)
		return false
	}
	if len(refs) > 0 {
		detail += "; " + describeModuleRefs(refs)
	}
	if s.DryRun {
		s.record(SectionDeploymentManager, item, ActionPlanned, "create "+detail, nil)
		return true
	}
	result := s.Client.DeploymentManager.TargetStates.Create(ctx, key, targetstates.CreateOptions{Body: version.body(modules)})
	if result.Err != nil {
		s.record(SectionDeploymentManager, item, ActionFailed, "create version", result.Err)
		return false
	}
	s.record(SectionDeploymentManager, item, ActionCreated, detail, nil)
	return true
}

// updateDeploymentVersion updates a draft which differs from the manifest
// and publishes it unless the manifest keeps it a draft. A published version
// is immutable: a change fails with a hint to add a new version. It reports
// whether the version was published by this call.
func (s *Syncer) updateDeploymentVersion(ctx context.Context, reader *api.Client, item, key string, version DeploymentVersionSpec, current jsonmodels.DeploymentTargetState) bool {
	if current.Status() != targetStateDraft {
		// A published version is immutable: its repository references were
		// resolved when it was created, so they are not resolved again for
		// the comparison
		changes := deploymentVersionDiff(version, moduleSkeleton(version), current)
		if len(changes) > 0 {
			fields := strings.Join(slices.Sorted(maps.Keys(changes)), ", ")
			s.record(SectionDeploymentManager, item, ActionFailed, "update "+fields,
				fmt.Errorf("version %q is published and can not be changed (its %s differ from the manifest): add the change as a new version, or add versions to the deployment's recreateOn to recreate the deployment with the changed version", version.Version, fields))
			return false
		}
		s.record(SectionDeploymentManager, item, ActionUnchanged, s.newerReferencesNote(ctx, reader, version, current), nil)
		return false
	}

	// A draft follows the repository: its references are resolved again
	modules, _, err := resolveModules(ctx, reader, version)
	if err != nil {
		if s.DryRun {
			s.record(SectionDeploymentManager, item, ActionPlanned, "update the draft; "+unresolvedInDryRun(err), nil)
			return !version.Draft
		}
		s.record(SectionDeploymentManager, item, ActionFailed, "resolve repository references", err)
		return false
	}
	changes := deploymentVersionDiff(version, modules, current)

	var steps []string
	if len(changes) > 0 {
		steps = append(steps, "update "+strings.Join(slices.Sorted(maps.Keys(changes)), ", "))
	}
	if !version.Draft {
		steps = append(steps, "publish (becomes the active version)")
	}
	if len(steps) == 0 {
		s.record(SectionDeploymentManager, item, ActionUnchanged, "draft", nil)
		return false
	}
	detail := strings.Join(steps, ", ")
	if s.DryRun {
		s.record(SectionDeploymentManager, item, ActionPlanned, detail, nil)
		return !version.Draft
	}
	if len(changes) > 0 {
		result := s.Client.DeploymentManager.TargetStates.Update(ctx, key, version.Version, targetstates.UpdateOptions{Body: changes})
		if result.Err != nil {
			s.record(SectionDeploymentManager, item, ActionFailed, "update draft", result.Err)
			return false
		}
	}
	if !version.Draft {
		result := s.Client.DeploymentManager.TargetStates.Publish(ctx, key, version.Version, targetstates.PublishOptions{})
		if result.Err != nil {
			s.record(SectionDeploymentManager, item, ActionFailed, "publish", result.Err)
			return false
		}
	}
	s.record(SectionDeploymentManager, item, ActionUpdated, detail, nil)
	return !version.Draft
}

// deploymentVersionDiff returns the fields of a version which differ from
// the manifest: the description (when set) and the modules (resolved, or
// the skeleton of a published version). Modules count as
// unchanged when the stored modules contain the declared values.
func deploymentVersionDiff(version DeploymentVersionSpec, modules []any, current jsonmodels.DeploymentTargetState) map[string]any {
	changes := map[string]any{}
	if version.Description != "" && version.Description != current.Description() {
		changes["description"] = version.Description
	}
	stored := current.Get("modules")
	if !stored.Exists() || !modulesMatch(modules, stored.Raw) {
		changes["modules"] = modules
	}
	return changes
}

// deleteDeploymentVersion deletes a version if it exists. The active version
// can not be deleted.
func (s *Syncer) deleteDeploymentVersion(ctx context.Context, key, version string, found bool, active string) {
	item := key + "@" + version
	switch {
	case !found:
		s.record(SectionDeploymentManager, item, ActionUnchanged, "absent", nil)
		return
	case version == active:
		s.record(SectionDeploymentManager, item, ActionFailed, "delete version",
			fmt.Errorf("version %q is the active version of the deployment and can not be deleted: set activeVersion to another version first", version))
		return
	case s.DryRun:
		s.record(SectionDeploymentManager, item, ActionPlanned, "delete", nil)
		return
	}
	result := s.Client.DeploymentManager.TargetStates.Delete(ctx, key, version, targetstates.DeleteOptions{})
	if result.Err != nil {
		s.record(SectionDeploymentManager, item, ActionFailed, "delete version", result.Err)
		return
	}
	s.record(SectionDeploymentManager, item, ActionDeleted, "", nil)
}

// ensureActiveVersion makes activeVersion the active version of the
// deployment: a draft is published, a published version is activated (a
// rollback). It returns the active version afterwards. notCreated are the
// versions the run failed to create, which can't be activated.
func (s *Syncer) ensureActiveVersion(ctx context.Context, reader *api.Client, spec DeploymentSpec, existing map[string]jsonmodels.DeploymentTargetState, active string, notCreated map[string]bool) string {
	item := spec.Key + "/activeVersion"
	want := spec.ActiveVersion
	if want == active {
		s.record(SectionDeploymentManager, item, ActionUnchanged, want, nil)
		return active
	}
	if notCreated[want] {
		s.record(SectionDeploymentManager, item, ActionFailed, "activate "+want,
			fmt.Errorf("version %q could not be created (see %s@%s)", want, spec.Key, want))
		return active
	}

	status := ""
	if current, ok := existing[want]; ok {
		status = current.Status()
	} else if listedVersion(spec, want) {
		// Created in this run (or planned in a dry run)
		status = targetStateDraft
		if !s.DryRun {
			result := reader.DeploymentManager.TargetStates.Get(ctx, spec.Key, want, targetstates.GetOptions{})
			if result.Err != nil {
				s.record(SectionDeploymentManager, item, ActionFailed, "activate "+want, result.Err)
				return active
			}
			status = result.Data.Status()
		}
	} else {
		s.record(SectionDeploymentManager, item, ActionFailed, "activate "+want,
			fmt.Errorf("version %q does not exist in the deployment and is not listed in its versions", want))
		return active
	}

	detail := "publish " + want
	if status == targetStatePublished {
		detail = "activate " + want + " (rollback)"
	}
	if s.DryRun {
		s.record(SectionDeploymentManager, item, ActionPlanned, detail, nil)
		return want
	}
	var err error
	if status == targetStatePublished {
		err = s.Client.DeploymentManager.TargetStates.Activate(ctx, spec.Key, want, targetstates.ActivateOptions{}).Err
	} else {
		err = s.Client.DeploymentManager.TargetStates.Publish(ctx, spec.Key, want, targetstates.PublishOptions{}).Err
	}
	if err != nil {
		s.record(SectionDeploymentManager, item, ActionFailed, detail, err)
		return active
	}
	s.record(SectionDeploymentManager, item, ActionUpdated, detail, nil)
	return want
}

// listedVersion reports whether a version is listed (and present) in the
// versions of a deployment
func listedVersion(spec DeploymentSpec, version string) bool {
	return slices.ContainsFunc(spec.Versions.Items, func(v DeploymentVersionSpec) bool {
		return v.Version == version && !v.Absent()
	})
}

// jsonSubset reports whether the existing JSON value contains the desired
// value: objects may have additional keys, arrays must have the same length
// and contain the desired items in order, other values must be equal. The
// API adds fields to what it stores (e.g. the progress of a gate), which do
// not count as a difference.
func jsonSubset(desired any, existingRaw string) bool {
	want, ok := jsonValue(desired)
	if !ok {
		return false
	}
	var have any
	if err := json.Unmarshal([]byte(existingRaw), &have); err != nil {
		return false
	}
	return subsetValue(want, have)
}

func subsetValue(want, have any) bool {
	switch w := want.(type) {
	case map[string]any:
		h, ok := have.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range w {
			current, ok := h[key]
			if !ok || !subsetValue(value, current) {
				return false
			}
		}
		return true
	case []any:
		h, ok := have.([]any)
		if !ok || len(h) != len(w) {
			return false
		}
		for i := range w {
			if !subsetValue(w[i], h[i]) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(want, have)
	}
}

// jsonEqualOr is jsonEqual with a fallback for a missing existing value
func jsonEqualOr(desired any, existingRaw, fallback string) bool {
	if existingRaw == "" {
		existingRaw = fallback
	}
	return jsonEqual(desired, existingRaw)
}

// jsonValue round-trips a value through JSON, so numbers and maps compare
// like decoded JSON
func jsonValue(value any) (any, bool) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false
	}
	return out, true
}

// gateRuntimeFields are written by the gate controller as a rollout
// progresses; export leaves them out of the gate configuration
var gateRuntimeFields = []string{"activeStepId", "opened", "openedAt", "approvedAt", "approvedBy"}

// withoutGateRuntimeFields removes the gate progress from a gate configuration
func withoutGateRuntimeFields(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			if slices.Contains(gateRuntimeFields, key) {
				continue
			}
			out[key] = withoutGateRuntimeFields(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = withoutGateRuntimeFields(item)
		}
		return out
	default:
		return value
	}
}

// exportDeploymentManager reads the deployments of the tenant and their
// versions, sorted by key and in the order the versions were created. The
// gate progress (opened steps, approvals) is left out of the gate
// configuration. A tenant without the Deployment Manager (it is in private
// preview) exports nothing.
func exportDeploymentManager(ctx context.Context, client *api.Client) (*DeploymentManagerSpec, error) {
	items, err := listDeployments(ctx, client)
	if err != nil {
		if api.ErrHasStatus(err, 403, 404) {
			skipUnavailable(SectionDeploymentManager, "the Deployment Manager (private preview)")
			return nil, nil
		}
		return nil, err
	}
	keys := slices.Sorted(maps.Keys(items))
	spec := &DeploymentManagerSpec{}
	for _, key := range keys {
		item := items[key]
		deployment := DeploymentSpec{
			Key:            key,
			Name:           item.Name(),
			Description:    item.Description(),
			GateController: item.GateController(),
			ActiveVersion:  item.ActiveTargetStateVersion(),
		}
		resolution := int(item.PriorityResolution())
		deployment.PriorityResolution = &resolution
		if item.AllowClientSuppliedPriority() {
			allow := true
			deployment.AllowClientSuppliedPriority = &allow
		}
		if status := item.Status(); status != "" && status != "ACTIVE" {
			deployment.Status = status
			if reason := item.StatusReason(); reason != "" {
				deployment.StatusReason = &reason
			}
		}
		if config, ok := item.Get("gateConfiguration").Value().(map[string]any); ok && len(config) > 0 {
			deployment.GateConfiguration = integralNumbers(withoutGateRuntimeFields(config)).(map[string]any)
		}
		deployment.SafetyConditions = safetyConditionsOf(item)

		versions, order, err := listTargetStates(ctx, client, key)
		if err != nil {
			return nil, fmt.Errorf("versions of deployment %q: %w", key, err)
		}
		for _, version := range order {
			state := versions[version]
			v := DeploymentVersionSpec{
				Version:     version,
				Description: state.Description(),
				Draft:       state.Status() == targetStateDraft,
			}
			for _, module := range state.Get("modules").Array() {
				if value, ok := module.Value().(map[string]any); ok {
					v.Modules = append(v.Modules, integralNumbers(value).(map[string]any))
				}
			}
			deployment.Versions.Items = append(deployment.Versions.Items, v)
		}
		spec.Deployments.Items = append(spec.Deployments.Items, deployment)
	}
	sort.SliceStable(spec.Deployments.Items, func(i, j int) bool { return spec.Deployments.Items[i].Key < spec.Deployments.Items[j].Key })
	if spec.Deployments.Len() == 0 {
		return nil, nil
	}
	return spec, nil
}

// newerReferencesNote is the detail of an unchanged published version whose
// version selectors now select other versions: the version stays as it was
// published, and a new version is needed to roll the newer items out. The
// lookup is best effort: when it fails the note is left out.
func (s *Syncer) newerReferencesNote(ctx context.Context, reader *api.Client, version DeploymentVersionSpec, current jsonmodels.DeploymentTargetState) string {
	if !version.hasModuleRefs() {
		return ""
	}
	_, refs, err := resolveModules(ctx, reader, version)
	if err != nil {
		return ""
	}
	notes := newerReferences(refs, current.Get("modules").Raw)
	if len(notes) == 0 {
		return ""
	}
	return strings.Join(notes, "; ") + ": add a new version to roll it out"
}

// moduleKeys are the parts of a module and payload which the manifest
// declares: a part the stored module has and the manifest leaves out was
// removed, which counts as a change (other fields which the API adds to what
// it stores do not)
var moduleKeys = []string{"name", "description", "selectionCriteria", "payload"}
var payloadKeys = []string{"firmware", "software", "configuration", "parameters"}

// modulesMatch reports whether the stored modules match the desired ones:
// the stored modules contain the desired values (jsonSubset), and no module
// or payload part the stored modules have was removed from the manifest
func modulesMatch(desired []any, storedRaw string) bool {
	if !jsonSubset(desired, storedRaw) {
		return false
	}
	stored := gjson.Parse(storedRaw).Array()
	for i, module := range desired {
		want := asMap(module)
		have := stored[i]
		for _, key := range moduleKeys {
			if _, ok := want[key]; !ok && present(have.Get(key)) {
				return false
			}
		}
		payload := asMap(want["payload"])
		for _, key := range payloadKeys {
			if _, ok := payload[key]; !ok && present(have.Get("payload."+key)) {
				return false
			}
		}
	}
	return true
}

// present reports whether a stored value is set: not missing, null or empty
func present(value gjson.Result) bool {
	if !value.Exists() || value.Type == gjson.Null {
		return false
	}
	if value.IsArray() {
		return len(value.Array()) > 0
	}
	if value.IsObject() {
		return len(value.Map()) > 0
	}
	return value.String() != ""
}

// unresolvedInDryRun describes a repository reference which a dry run could
// not resolve: the item may be created by the repository sections of the
// same manifest when it is applied
func unresolvedInDryRun(err error) string {
	return fmt.Sprintf("repository references are resolved when the manifest is applied (not in the tenant yet: %v)", err)
}
