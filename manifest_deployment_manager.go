package main

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The Deployment Manager is in private preview: it is not available in
// every tenant and its API may still change. The manifest section, the
// schema and the run output say so.
const deploymentManagerPreviewNote = "private preview: the Deployment Manager is not generally available, the tenant must be subscribed to the deployment-admin-api microservice, and the section may change with the API"

// DeploymentManagerSpec declares the deployments of the Deployment Manager
// (gated rollouts of firmware, software and configuration to device fleets)
type DeploymentManagerSpec struct {
	Deployments ManagedList[DeploymentSpec] `yaml:"deployments" json:"deployments,omitempty,omitzero" jsonschema:"description=Deployments (rollout profiles) with their versions\\, matched by key. A list (additive: deployments which are not listed are never changed and only deployments with state absent are deleted) or {mode: exact\\, items: [...]}: the deployments which are not listed are deleted too\\, with all their versions (an empty list deletes every deployment)"`
}

// Deployment states
const (
	DeploymentStatePresent = "present"
	DeploymentStateAbsent  = "absent"
)

// DeploymentStates are the values of deployments[].state and versions[].state
var DeploymentStates = []string{DeploymentStatePresent, DeploymentStateAbsent}

// DeploymentStatuses are the values of deployments[].status
var DeploymentStatuses = []string{"ACTIVE", "PAUSED", "STOPPED"}

// DeploymentRecreateSettings are the settings recreateOn accepts
var DeploymentRecreateSettings = []string{"priorityResolution", "gateController", "gateConfiguration", "versions"}

// recreatesOn reports whether a change of the setting may recreate the
// deployment
func (d DeploymentSpec) recreatesOn(setting string) bool {
	return slices.Contains(d.RecreateOn, setting)
}

// DeploymentSafetyConditionTypes and DeploymentSafetyConditionActions are
// the values of deployments[].safetyConditions[].type and .action
var (
	DeploymentSafetyConditionTypes   = []string{"MAX_ERROR_RATE", "MAX_IN_PROGRESS_COUNT", "MAX_IN_PROGRESS_RATE"}
	DeploymentSafetyConditionActions = []string{"PAUSE", "STOP"}
)

// deploymentKeyPattern is the pattern of a deployment key (it is also the
// suffix of the c8y_Deployment_<key> fragments of the devices)
var deploymentKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// reservedDeploymentVersions are path segments of the API which can not be
// versions
var reservedDeploymentVersions = []string{"latest", "active"}

// DeploymentSpec ensures a deployment (a rollout profile) exists with its
// versions, or (state: absent) that it does not exist
type DeploymentSpec struct {
	Key string `yaml:"key" json:"key" jsonschema:"description=Stable key of the deployment; identifies it and names the c8y_Deployment_<key> fragments of the devices (letters\\, digits\\, _ and -; at most 128 characters),pattern=^[a-zA-Z0-9_-]{1\\,128}$,example=linux-fleet"`

	// State is present (the default) or absent
	State string `yaml:"state" json:"state,omitempty" jsonschema:"description=present (default) creates or updates the deployment; absent deletes the deployment and all its versions if it exists (an absent entry may keep its other fields: they are ignored),enum=present,enum=absent"`

	// RenamedFrom are previous keys: a key can not be changed, so the
	// deployment is recreated under the new key and the old one deleted
	RenamedFrom []string `yaml:"renamedFrom" json:"renamedFrom,omitempty" jsonschema:"description=Previous keys of the deployment. A key can not be changed\\, so when no deployment has the key but one has a previous key\\, it is created under the new key with the settings and versions of the old one (settings and versions in the manifest win) and the old one is deleted; when the key exists already\\, the deployments with a previous key are deleted. Devices which poll the old key have to poll the new one,example=linux-fleet-old"`

	// RecreateOn are the settings whose change recreates the deployment
	// when it can't be applied in place
	RecreateOn []string `yaml:"recreateOn" json:"recreateOn,omitempty" jsonschema:"description=Settings whose change may recreate the deployment under the same key\\, with its versions copied as they are stored (in mode exact only the listed versions and the active version) and its active version kept. priorityResolution can never change\\, so a different value recreates it; a gateController or gateConfiguration change is applied in place when the API accepts it and recreates the deployment when the API refuses it (e.g. while a step is active). versions recreates it when a published version (which can never change) differs from the manifest\\, and creates the changed versions from the manifest. Recreating resets the rollout progress. Without it such a change fails,enum=priorityResolution,enum=gateController,enum=gateConfiguration,enum=versions"`

	Name        string `yaml:"name" json:"name,omitempty" jsonschema:"description=Name of the deployment shown in the UI (required unless state is absent),example=Linux fleet"`
	Description string `yaml:"description" json:"description,omitempty" jsonschema:"description=Description of the deployment (left alone when omitted)"`

	GateController string `yaml:"gateController" json:"gateController,omitempty" jsonschema:"description=Gate controller which opens the rollout steps (required unless state is absent),example=stepped"`

	// GateConfiguration is owned by the gate controller, which also writes
	// its progress into it
	GateConfiguration map[string]any `yaml:"gateConfiguration" json:"gateConfiguration,omitempty" jsonschema:"description=Configuration of the gate controller (for the stepped controller: steps with id\\, threshold and preconditions; with gateController stepped a threshold may be a percentage of priorityResolution such as 30%\\, converted to the number of priorities\\, and a precondition duration may be written as 30s\\, 5m\\, 1h30m or 2d\\, converted to ISO 8601); only written when the deployment's configuration does not contain these values\\, which can reset the gate progress; left alone when omitted"`

	// PriorityResolution can only be set when the deployment is created
	PriorityResolution *int `yaml:"priorityResolution" json:"priorityResolution,omitempty" jsonschema:"description=Size of the device priority space (the granularity of the rollout); only set when the deployment is created\\, since it can never be changed (an existing deployment with another value fails\\, or is recreated when recreateOn lists priorityResolution),minimum=100,maximum=10000,example=10000"`

	AllowClientSuppliedPriority *bool `yaml:"allowClientSuppliedPriority" json:"allowClientSuppliedPriority,omitempty" jsonschema:"description=Let devices supply their own priority (left alone when omitted)"`

	Status       string  `yaml:"status" json:"status,omitempty" jsonschema:"description=Status of the rollout: ACTIVE\\, PAUSED or STOPPED (left alone when omitted\\, so a pause by the emergency stop service is kept),enum=ACTIVE,enum=PAUSED,enum=STOPPED"`
	StatusReason *string `yaml:"statusReason" json:"statusReason,omitempty" jsonschema:"description=Reason of the status shown in the UI (left alone when omitted)"`

	SafetyConditions []DeploymentSafetyConditionSpec `yaml:"safetyConditions" json:"safetyConditions,omitempty" jsonschema:"description=Conditions which pause or stop the rollout; replaced as a whole when they differ; left alone when omitted"`

	Versions ManagedList[DeploymentVersionSpec] `yaml:"versions" json:"versions,omitempty,omitzero" jsonschema:"description=Versions (target states) of the deployment\\, matched by version. A list (additive: versions which are not listed are kept and only versions with state absent are deleted) or {mode: exact\\, items: [...]}: the versions which are not listed are deleted too (except the active version). Versions are created in the order listed; each version which is not a draft becomes the active one when it is created"`

	// ActiveVersion is published or activated last
	ActiveVersion string `yaml:"activeVersion" json:"activeVersion,omitempty" jsonschema:"description=Version which is rolled out: published when it is a draft\\, activated (a rollback) when it was published before; applied after the versions are created and updated and before versions are deleted; left alone when omitted,example=1.0.0"`
}

// Absent reports whether the deployment is to be deleted
func (d DeploymentSpec) Absent() bool {
	return strings.TrimSpace(d.State) == DeploymentStateAbsent
}

// DeploymentSafetyConditionSpec is a condition which pauses or stops a rollout
type DeploymentSafetyConditionSpec struct {
	Type    string  `yaml:"type" json:"type" jsonschema:"description=What is measured,enum=MAX_ERROR_RATE,enum=MAX_IN_PROGRESS_COUNT,enum=MAX_IN_PROGRESS_RATE"`
	Value   float64 `yaml:"value" json:"value" jsonschema:"description=The limit the measured value must exceed: a fraction from 0 to 1 for the rates (0.1 is 10%)\\, a number of devices for MAX_IN_PROGRESS_COUNT,minimum=0"`
	Action  string  `yaml:"action" json:"action" jsonschema:"description=What happens when the limit is exceeded,enum=PAUSE,enum=STOP"`
	Enabled *bool   `yaml:"enabled" json:"enabled,omitempty" jsonschema:"description=Whether the condition is checked (default true)"`
}

// body is the condition as the API stores it
func (c DeploymentSafetyConditionSpec) body() map[string]any {
	enabled := true
	if c.Enabled != nil {
		enabled = *c.Enabled
	}
	return map[string]any{"type": c.Type, "value": c.Value, "action": c.Action, "enabled": enabled}
}

// DeploymentVersionSpec is a version (target state) of a deployment
type DeploymentVersionSpec struct {
	Version string `yaml:"version" json:"version" jsonschema:"description=Version; identifies the version within its deployment,example=1.0.0"`

	// State is present (the default) or absent
	State string `yaml:"state" json:"state,omitempty" jsonschema:"description=present (default) creates the version (or updates a draft); absent deletes it if it exists (the active version can not be deleted; an absent entry may keep its other fields: they are ignored),enum=present,enum=absent"`

	Description string `yaml:"description" json:"description,omitempty" jsonschema:"description=Description of the version"`

	// Draft versions can be edited; a published version is immutable
	Draft bool `yaml:"draft" json:"draft,omitempty" jsonschema:"description=Create the version as a draft (it can be changed and is not rolled out until it is published\\, e.g. with activeVersion); by default a new version is published and becomes the active one. Ignored for a version which is published already"`

	// Modules are the parts of the desired state, selected per device
	Modules []map[string]any `yaml:"modules" json:"modules" jsonschema:"description=Modules of the version as the API stores them: each with selectionCriteria (an empty list matches every device) and a payload with firmware\\, software\\, configuration and parameters; a published version is immutable\\, so changed modules need a new version. A firmware or software entry with a versionSelector (latest\\, ^1.6 or an exact version such as 1.2.3) and a configuration entry with a name and no url are looked up in the tenant's repository when the version is created or a draft is synced (the version and url are filled in); a published version keeps what it was published with"`
}

// Absent reports whether the version is to be deleted
func (v DeploymentVersionSpec) Absent() bool {
	return strings.TrimSpace(v.State) == DeploymentStateAbsent
}

// body is the target state body of a new version with the resolved modules
func (v DeploymentVersionSpec) body(modules []any) map[string]any {
	body := map[string]any{
		"version": v.Version,
		"modules": modules,
		"draft":   v.Draft,
	}
	if v.Description != "" {
		body["description"] = v.Description
	}
	return body
}

// modules returns the modules as a JSON array (never nil)
func (v DeploymentVersionSpec) modules() []any {
	modules := make([]any, 0, len(v.Modules))
	for _, module := range v.Modules {
		modules = append(modules, module)
	}
	return modules
}

// validateDeploymentManager checks the deployments: keys are required,
// valid and unique, present deployments have a name and a gate controller,
// and the enum values are known. Entries with state absent may keep their
// other fields: they are ignored.
func validateDeploymentManager(spec *DeploymentManagerSpec) []string {
	if spec == nil {
		return nil
	}
	var errs []string
	keys := map[string]bool{}
	renamedFrom := map[string]string{} // previous key -> deployment key
	errs = append(errs, spec.Deployments.validateMode("deploymentManager.deployments")...)
	for i, deployment := range spec.Deployments.Items {
		label := spec.Deployments.itemPath("deploymentManager.deployments", i)
		switch {
		case deployment.Key == "":
			errs = append(errs, label+": key is required")
		case !deploymentKeyPattern.MatchString(deployment.Key):
			errs = append(errs, fmt.Sprintf("%s: key %q may only contain letters, digits, _ and - (at most 128 characters)", label, deployment.Key))
		case keys[deployment.Key]:
			errs = append(errs, fmt.Sprintf("%s: duplicate deployment key %q", label, deployment.Key))
		}
		keys[deployment.Key] = true
		if deployment.State != "" && !slices.Contains(DeploymentStates, deployment.State) {
			errs = append(errs, fmt.Sprintf("%s: unknown state %q: supported values are %s", label, deployment.State, strings.Join(DeploymentStates, ", ")))
		}
		if deployment.Absent() {
			continue
		}
		for j, previous := range deployment.RenamedFrom {
			previousLabel := fmt.Sprintf("%s.renamedFrom[%d]", label, j)
			switch {
			case !deploymentKeyPattern.MatchString(previous):
				errs = append(errs, fmt.Sprintf("%s: key %q may only contain letters, digits, _ and - (at most 128 characters)", previousLabel, previous))
			case previous == deployment.Key:
				errs = append(errs, fmt.Sprintf("%s: %q is the key of the deployment itself", previousLabel, previous))
			case renamedFrom[previous] != "":
				errs = append(errs, fmt.Sprintf("%s: %q is a previous key of deployment %q too", previousLabel, previous, renamedFrom[previous]))
			}
			renamedFrom[previous] = deployment.Key
		}
		if strings.TrimSpace(deployment.Name) == "" {
			errs = append(errs, label+": name is required")
		}
		if strings.TrimSpace(deployment.GateController) == "" {
			errs = append(errs, label+": gateController is required")
		}
		for j, setting := range deployment.RecreateOn {
			if !slices.Contains(DeploymentRecreateSettings, setting) {
				errs = append(errs, fmt.Sprintf("%s.recreateOn[%d]: unknown setting %q: supported values are %s", label, j, setting, strings.Join(DeploymentRecreateSettings, ", ")))
			}
		}
		if deployment.Status != "" && !slices.Contains(DeploymentStatuses, deployment.Status) {
			errs = append(errs, fmt.Sprintf("%s: unknown status %q: supported values are %s", label, deployment.Status, strings.Join(DeploymentStatuses, ", ")))
		}
		if p := deployment.PriorityResolution; p != nil && (*p < 100 || *p > 10000) {
			errs = append(errs, fmt.Sprintf("%s.priorityResolution: must be between 100 and 10000 (got %d)", label, *p))
		}
		if deployment.GateConfiguration != nil && len(deployment.GateConfiguration) == 0 {
			errs = append(errs, label+".gateConfiguration: must not be empty (omit it to leave the configuration alone)")
		}
		errs = append(errs, validateGateThresholds(label+".gateConfiguration", deployment)...)
		for j, condition := range deployment.SafetyConditions {
			conditionLabel := fmt.Sprintf("%s.safetyConditions[%d]", label, j)
			if !slices.Contains(DeploymentSafetyConditionTypes, condition.Type) {
				errs = append(errs, fmt.Sprintf("%s: unknown type %q: supported values are %s", conditionLabel, condition.Type, strings.Join(DeploymentSafetyConditionTypes, ", ")))
			}
			if !slices.Contains(DeploymentSafetyConditionActions, condition.Action) {
				errs = append(errs, fmt.Sprintf("%s: unknown action %q: supported values are %s", conditionLabel, condition.Action, strings.Join(DeploymentSafetyConditionActions, ", ")))
			}
			if condition.Value < 0 || (condition.Type != "MAX_IN_PROGRESS_COUNT" && condition.Value > 1) {
				errs = append(errs, fmt.Sprintf("%s: value %v is out of range (0 to 1 for a rate, 0 or more for MAX_IN_PROGRESS_COUNT)", conditionLabel, condition.Value))
			}
		}
		errs = append(errs, deployment.Versions.validateMode(label+".versions")...)
		versions := map[string]bool{}
		absent := map[string]bool{}
		for j, version := range deployment.Versions.Items {
			versionLabel := deployment.Versions.itemPath(label+".versions", j)
			switch {
			case strings.TrimSpace(version.Version) == "":
				errs = append(errs, versionLabel+": version is required")
			case version.Version != strings.TrimSpace(version.Version):
				errs = append(errs, fmt.Sprintf("%s: version %q must not start or end with spaces", versionLabel, version.Version))
			case slices.Contains(reservedDeploymentVersions, version.Version):
				errs = append(errs, fmt.Sprintf("%s: version %q is reserved by the API", versionLabel, version.Version))
			case versions[version.Version]:
				errs = append(errs, fmt.Sprintf("%s: duplicate version %q", versionLabel, version.Version))
			}
			versions[version.Version] = true
			if version.State != "" && !slices.Contains(DeploymentStates, version.State) {
				errs = append(errs, fmt.Sprintf("%s: unknown state %q: supported values are %s", versionLabel, version.State, strings.Join(DeploymentStates, ", ")))
			}
			if version.Absent() {
				absent[version.Version] = true
			} else {
				errs = append(errs, validateModuleRefs(versionLabel, version)...)
			}
		}
		if deployment.ActiveVersion != "" {
			if absent[deployment.ActiveVersion] {
				errs = append(errs, fmt.Sprintf("%s.activeVersion: version %q has state absent", label, deployment.ActiveVersion))
			} else if deployment.Versions.Exact() && !versions[deployment.ActiveVersion] {
				errs = append(errs, fmt.Sprintf("%s.activeVersion: version %q is not listed (versions has mode exact)", label, deployment.ActiveVersion))
			}
		}
	}
	for i, deployment := range spec.Deployments.Items {
		if owner := renamedFrom[deployment.Key]; owner != "" && !deployment.Absent() {
			errs = append(errs, fmt.Sprintf("%s: key %q is a previous key of deployment %q (renamedFrom), which would delete it", spec.Deployments.itemPath("deploymentManager.deployments", i), deployment.Key, owner))
		}
	}
	return errs
}

// count is the number of listed deployments
func (spec *DeploymentManagerSpec) count() int {
	if spec == nil {
		return 0
	}
	return spec.Deployments.Len()
}

// active reports whether the section has anything to sync: listed
// deployments, or mode exact (an empty exact list deletes every deployment)
func (spec *DeploymentManagerSpec) active() bool {
	return spec != nil && !spec.Deployments.IsZero()
}

// steppedGateController is the gate controller whose step thresholds may be
// given as percentages
const steppedGateController = "stepped"

// validateGateThresholds checks the step thresholds of the gate
// configuration: a string threshold must be a percentage from 0% to 100%,
// and percentages are only accepted for the stepped gate controller (the
// configuration of other controllers is passed through as it is)
func validateGateThresholds(label string, deployment DeploymentSpec) []string {
	var errs []string
	steps, _ := deployment.GateConfiguration["steps"].([]any)
	for i, step := range steps {
		fields, ok := step.(map[string]any)
		if !ok {
			continue
		}
		value, ok := fields["threshold"].(string)
		if !ok {
			continue
		}
		stepLabel := fmt.Sprintf("%s.steps[%d].threshold", label, i)
		if _, err := parsePercentage(value); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", stepLabel, err))
			continue
		}
		if deployment.GateController != steppedGateController {
			errs = append(errs, fmt.Sprintf("%s: a percentage threshold (%s) needs gateController %s; give the number of priorities for other gate controllers", stepLabel, value, steppedGateController))
		}
	}
	for i, step := range steps {
		fields, _ := step.(map[string]any)
		preconditions, _ := fields["preconditions"].([]any)
		for j, precondition := range preconditions {
			value, ok := asMap(precondition)["value"].(string)
			if !ok || isISODuration(value) {
				continue
			}
			valueLabel := fmt.Sprintf("%s.steps[%d].preconditions[%d].value", label, i, j)
			if _, _, err := parseHumanDuration(value); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %q must be an ISO 8601 duration (PT5M) or a duration such as 30s, 5m, 1h30m or 2d", valueLabel, value))
				continue
			}
			if deployment.GateController != steppedGateController {
				errs = append(errs, fmt.Sprintf("%s: a duration such as %s needs gateController %s; write it as an ISO 8601 duration for other gate controllers", valueLabel, value, steppedGateController))
			}
		}
	}
	return errs
}

// isISODuration reports whether a value looks like an ISO 8601 duration
// (PT5M, P1D); it is passed to the gate controller as it is
func isISODuration(value string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(value)), "P")
}

// humanDays matches the leading days of a duration such as 2d or 1d12h
var humanDays = regexp.MustCompile(`^(\d+)d(.*)$`)

// parseHumanDuration parses a duration such as 30s, 5m, 1h30m, 2d or 1d12h
// (Go durations plus whole days) into whole days and the rest
func parseHumanDuration(value string) (days int64, rest time.Duration, err error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if m := humanDays.FindStringSubmatch(value); m != nil {
		days, err = strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return 0, 0, err
		}
		value = m[2]
		if value == "" {
			return days, 0, nil
		}
	}
	rest, err = time.ParseDuration(value)
	if err != nil {
		return 0, 0, err
	}
	if rest < 0 {
		return 0, 0, fmt.Errorf("negative duration %q", value)
	}
	return days, rest, nil
}

// isoDuration formats days and a duration as an ISO 8601 duration: 2d is
// P2D, 5m is PT5M, 1d12h is P1DT12H and 0s is PT0S. Days are only used
// when they are written as days.
func isoDuration(days int64, rest time.Duration) string {
	var b strings.Builder
	b.WriteString("P")
	if days > 0 {
		b.WriteString(strconv.FormatInt(days, 10) + "D")
	}
	if rest > 0 || days == 0 {
		b.WriteString("T")
		hours := int64(rest / time.Hour)
		minutes := int64(rest % time.Hour / time.Minute)
		seconds := (rest % time.Minute).Seconds()
		if hours > 0 {
			b.WriteString(strconv.FormatInt(hours, 10) + "H")
		}
		if minutes > 0 {
			b.WriteString(strconv.FormatInt(minutes, 10) + "M")
		}
		if seconds > 0 || (hours == 0 && minutes == 0) {
			b.WriteString(strconv.FormatFloat(seconds, 'f', -1, 64) + "S")
		}
	}
	return b.String()
}

// parsePercentage parses a threshold percentage such as "30%" or "12.5%"
func parsePercentage(value string) (float64, error) {
	number, ok := strings.CutSuffix(strings.TrimSpace(value), "%")
	if !ok {
		return 0, fmt.Errorf("%q must be a number or a percentage such as 30%%", value)
	}
	percent, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
	if err != nil || math.IsNaN(percent) || percent < 0 || percent > 100 {
		return 0, fmt.Errorf("%q must be a percentage from 0%% to 100%%", value)
	}
	return percent, nil
}

// defaultPriorityResolution is the priorityResolution the API gives a new
// deployment when none is set
const defaultPriorityResolution = 10000

// gateConfigurationFor returns the gate configuration to write for a
// deployment with the priority resolution: for the stepped gate controller,
// percentage thresholds are converted to the number of priorities (rounded
// to the nearest, so 100% is the whole resolution) and durations such as 5m
// in the preconditions to ISO 8601 (PT5M). Other values are left as
// they are; the manifest is not changed.
func (d DeploymentSpec) gateConfigurationFor(resolution int64) map[string]any {
	if d.GateConfiguration == nil || d.GateController != steppedGateController {
		return d.GateConfiguration
	}
	steps, ok := d.GateConfiguration["steps"].([]any)
	if !ok {
		return d.GateConfiguration
	}
	config := maps.Clone(d.GateConfiguration)
	converted := make([]any, len(steps))
	for i, step := range steps {
		converted[i] = step
		fields, ok := step.(map[string]any)
		if !ok {
			continue
		}
		fields = maps.Clone(fields)
		if value, ok := fields["threshold"].(string); ok {
			if percent, err := parsePercentage(value); err == nil { // else reported by validate
				fields["threshold"] = int64(math.Round(percent / 100 * float64(resolution)))
			}
		}
		if preconditions, ok := fields["preconditions"].([]any); ok {
			fields["preconditions"] = isoPreconditions(preconditions)
		}
		converted[i] = fields
	}
	config["steps"] = converted
	return config
}

// creationResolution is the priorityResolution of a deployment which is
// created from the manifest
func (d DeploymentSpec) creationResolution() int64 {
	if d.PriorityResolution != nil {
		return int64(*d.PriorityResolution)
	}
	return defaultPriorityResolution
}

// isoPreconditions returns the preconditions with durations such as 5m
// written as ISO 8601 durations
func isoPreconditions(preconditions []any) []any {
	out := make([]any, len(preconditions))
	for i, precondition := range preconditions {
		out[i] = precondition
		fields, ok := precondition.(map[string]any)
		if !ok {
			continue
		}
		value, ok := fields["value"].(string)
		if !ok || isISODuration(value) {
			continue
		}
		days, rest, err := parseHumanDuration(value)
		if err != nil {
			continue // reported by validate
		}
		fields = maps.Clone(fields)
		fields["value"] = isoDuration(days, rest)
		out[i] = fields
	}
	return out
}
