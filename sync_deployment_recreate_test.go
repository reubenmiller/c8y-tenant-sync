package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recreateFixture is a deployment with a resolution of 10000, two published
// versions (the older one active again after a rollback) and a draft
func recreateFixture(t *testing.T) (*fakeDeploymentManager, *Syncer) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{
		"key": "fleet", "name": "Fleet", "gateController": "stepped", "description": "kept",
		"gateConfiguration": map[string]any{"steps": []any{map[string]any{"id": "all", "threshold": 10000}}},
	})
	f.addState("fleet", map[string]any{"version": "1.0", "status": targetStatePublished, "modules": []any{softwareModule("1.0")}})
	f.addState("fleet", map[string]any{"version": "1.1", "status": targetStatePublished, "modules": []any{softwareModule("1.1")}})
	f.addState("fleet", map[string]any{"version": "1.2", "status": targetStateDraft, "modules": []any{softwareModule("1.2-rc")}})
	f.deployments["fleet"]["activeTargetStateVersion"] = "1.0" // rolled back
	return f, s
}

func versionsOf(f *fakeDeploymentManager, key string) map[string]string {
	out := map[string]string{}
	for _, state := range f.states[key] {
		out[state["version"].(string)] = state["status"].(string)
	}
	return out
}

func TestSyncDeploymentManagerRecreatesOnPriorityResolution(t *testing.T) {
	f, s := recreateFixture(t)
	resolution := 1000
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped", PriorityResolution: &resolution,
		RecreateOn: []string{"priorityResolution"},
	}}}}))
	r := dmResults(s)["fleet"]
	require.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "recreated: priorityResolution 10000 -> 1000 (copied 3 version(s): 1.0, 1.1, 1.2); the rollout progress is reset", r.Detail)

	d := f.deployments["fleet"]
	assert.EqualValues(t, 1000, d["priorityResolution"])
	assert.Equal(t, "kept", d["description"], "settings the manifest leaves out are kept")
	assert.NotNil(t, d["gateConfiguration"])
	assert.Equal(t, "ACTIVE", d["status"], "resumed once the versions are copied")
	assert.Equal(t, "1.0", d["activeTargetStateVersion"], "the rolled back version stays active")
	assert.Equal(t, map[string]string{"1.0": targetStatePublished, "1.1": targetStatePublished, "1.2": targetStateDraft}, versionsOf(f, "fleet"))
	assert.Equal(t, []string{
		"DELETE /fleet",
		"POST ",
		"PUT /fleet", // paused while the versions are copied
		"POST /fleet/targetstates",
		"POST /fleet/targetstates",
		"POST /fleet/targetstates",
		"POST /fleet/targetstates/1.0/activate",
		"PUT /fleet", // resumed
	}, f.writes)
}

func TestSyncDeploymentManagerRecreatesWhenGateUpdateIsRefused(t *testing.T) {
	f, s := recreateFixture(t)
	f.refuseGate = true
	spec := DeploymentSpec{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		GateConfiguration: map[string]any{"steps": []any{map[string]any{"id": "half", "threshold": "50%"}}},
		RecreateOn:        []string{"gateConfiguration"},
		Versions:          AdditiveList(DeploymentVersionSpec{Version: "1.2", State: DeploymentStateAbsent}),
	}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	results := dmResults(s)
	require.Equal(t, ActionUpdated, results["fleet"].Action, results["fleet"].Err)
	assert.Contains(t, results["fleet"].Detail, "recreated: the API refused to update gateConfiguration in place")
	assert.Contains(t, results["fleet"].Detail, "copied 2 version(s): 1.0, 1.1", "an absent version is not copied")
	steps := f.deployments["fleet"]["gateConfiguration"].(map[string]any)["steps"].([]any)
	assert.EqualValues(t, 5000, steps[0].(map[string]any)["threshold"])
	assert.Equal(t, results["fleet@1.2"].Action, ActionUnchanged, "absent and not copied")
	assert.Equal(t, map[string]string{"1.0": targetStatePublished, "1.1": targetStatePublished}, versionsOf(f, "fleet"))
}

func TestSyncDeploymentManagerGateUpdateInPlaceIsPreferred(t *testing.T) {
	f, s := recreateFixture(t)
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		GateConfiguration: map[string]any{"steps": []any{map[string]any{"id": "half", "threshold": 5000}}},
		RecreateOn:        []string{"gateConfiguration"},
	}}}}))
	r := dmResults(s)["fleet"]
	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "updated gateConfiguration", r.Detail)
	assert.Equal(t, []string{"PUT /fleet"}, f.writes, "no recreate when the API accepts the update")
}

func TestSyncDeploymentManagerRefusedGateUpdateSuggestsRecreateOn(t *testing.T) {
	f, s := recreateFixture(t)
	f.refuseGate = true
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		GateConfiguration: map[string]any{"steps": []any{map[string]any{"id": "half", "threshold": 5000}}},
	}}}}))
	r := dmResults(s)["fleet"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, "add gateConfiguration to recreateOn")
	assert.Equal(t, []string{"PUT /fleet"}, f.writes)
}

func TestSyncDeploymentManagerRecreateDryRun(t *testing.T) {
	f, s := recreateFixture(t)
	s.DryRun = true
	s.DryRunReader = s.Client
	resolution := 1000
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped", PriorityResolution: &resolution,
		RecreateOn: []string{"priorityResolution"},
	}}}}))
	r := dmResults(s)["fleet"]
	assert.Equal(t, ActionPlanned, r.Action, r.Err)
	assert.Equal(t, "delete and create again: priorityResolution 10000 -> 1000 (copied 3 version(s): 1.0, 1.1, 1.2); the rollout progress is reset", r.Detail)
	assert.Empty(t, f.writes)
}

func TestSyncDeploymentManagerRecreateCopyFailureStaysPaused(t *testing.T) {
	f, s := recreateFixture(t)
	f.refuseVersion = "1.1"
	resolution := 1000
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped", PriorityResolution: &resolution,
		RecreateOn: []string{"priorityResolution"},
	}}}}))
	r := dmResults(s)["fleet"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.Contains(t, r.Detail, "copy version 1.1; the deployment is left PAUSED")
	assert.ErrorContains(t, r.Err, "versions not copied: 1.1, 1.2")
	assert.Equal(t, "PAUSED", f.deployments["fleet"]["status"])
	assert.Equal(t, map[string]string{"1.0": targetStatePublished}, versionsOf(f, "fleet"))
}

func TestSyncDeploymentManagerRecreateKeepsAPause(t *testing.T) {
	f, s := recreateFixture(t)
	f.deployments["fleet"]["status"] = "PAUSED"
	f.deployments["fleet"]["statusReason"] = "emergency stop"
	resolution := 1000
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped", PriorityResolution: &resolution,
		RecreateOn: []string{"priorityResolution"},
	}}}}))
	require.Equal(t, ActionUpdated, dmResults(s)["fleet"].Action, dmResults(s)["fleet"].Err)
	assert.Equal(t, "PAUSED", f.deployments["fleet"]["status"])
	assert.Equal(t, "emergency stop", f.deployments["fleet"]["statusReason"])
}

func TestSyncDeploymentManagerRecreatesOnChangedPublishedVersion(t *testing.T) {
	f, s := recreateFixture(t)
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		RecreateOn: []string{"versions"},
		Versions: AdditiveList(
			DeploymentVersionSpec{Version: "1.0", Modules: []map[string]any{softwareModule("1.0")}},       // unchanged
			DeploymentVersionSpec{Version: "1.1", Modules: []map[string]any{softwareModule("1.1-fixed")}}, // changed
		),
	}}}}))
	results := dmResults(s)
	r := results["fleet"]
	require.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "recreated: published version(s) 1.1 differ from the manifest (copied 2 version(s): 1.0, 1.2; created 1.1 from the manifest); the rollout progress is reset", r.Detail)
	assert.Equal(t, ActionUnchanged, results["fleet@1.1"].Action, results["fleet@1.1"].Err)

	assert.Equal(t, map[string]string{"1.0": targetStatePublished, "1.1": targetStatePublished, "1.2": targetStateDraft}, versionsOf(f, "fleet"))
	var order []string
	for _, state := range f.states["fleet"] {
		order = append(order, state["version"].(string))
	}
	assert.Equal(t, []string{"1.0", "1.1", "1.2"}, order, "the versions keep their order")
	software := f.state("fleet", "1.1")["modules"].([]any)[0].(map[string]any)["payload"].(map[string]any)["software"].([]any)[0]
	assert.Equal(t, "1.1-fixed", software.(map[string]any)["version"])
	assert.Equal(t, "1.0", f.deployments["fleet"]["activeTargetStateVersion"], "the rolled back version stays active")

	// The next run finds nothing to change
	s.Results = nil
	f.writes = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		RecreateOn: []string{"versions"},
		Versions: AdditiveList(
			DeploymentVersionSpec{Version: "1.0", Modules: []map[string]any{softwareModule("1.0")}},
			DeploymentVersionSpec{Version: "1.1", Modules: []map[string]any{softwareModule("1.1-fixed")}},
		),
	}}}}))
	assert.Empty(t, f.writes)
}

func TestSyncDeploymentManagerChangedPublishedVersionSuggestsRecreateOn(t *testing.T) {
	f, s := recreateFixture(t)
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		Versions: AdditiveList(DeploymentVersionSpec{Version: "1.1", Modules: []map[string]any{softwareModule("1.1-fixed")}}),
	}}}}))
	r := dmResults(s)["fleet@1.1"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, `version "1.1" is published and can not be changed (its modules differ from the manifest)`)
	assert.ErrorContains(t, r.Err, "add versions to the deployment's recreateOn")
	assert.Empty(t, f.writes)
}

func TestSyncDeploymentManagerRecreateVersionsUnresolvedChangesNothing(t *testing.T) {
	f, s := recreateFixture(t)
	f.software = map[string][]string{}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		RecreateOn: []string{"versions"},
		Versions:   AdditiveList(DeploymentVersionSpec{Version: "1.1", Modules: []map[string]any{softwareRef("missing", "latest")}}),
	}}}}))
	r := dmResults(s)["fleet"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.Contains(t, r.Detail, "nothing changed")
	assert.ErrorContains(t, r.Err, "version 1.1: resolve repository references")
	assert.Empty(t, f.writes, "the deployment is not deleted")
}

func TestSyncDeploymentManagerRecreateExactDropsUnlistedVersions(t *testing.T) {
	f, s := recreateFixture(t)
	resolution := 1000
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped", PriorityResolution: &resolution,
		RecreateOn: []string{"priorityResolution"},
		Versions:   ExactList(DeploymentVersionSpec{Version: "1.1", Modules: []map[string]any{softwareModule("1.1")}}),
	}}}}))
	results := dmResults(s)
	r := results["fleet"]
	require.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "recreated: priorityResolution 10000 -> 1000 (copied 2 version(s): 1.0, 1.1; dropped 1 version(s) which are not listed: 1.2); the rollout progress is reset", r.Detail)
	assert.Equal(t, ActionDeleted, results["fleet@1.2"].Action, "the unlisted draft is not copied")
	assert.Equal(t, ActionSkipped, results["fleet@1.0"].Action, "the unlisted active version is kept")
	assert.Equal(t, map[string]string{"1.0": targetStatePublished, "1.1": targetStatePublished}, versionsOf(f, "fleet"))
	assert.Equal(t, "1.0", f.deployments["fleet"]["activeTargetStateVersion"])
	assert.NotContains(t, f.writes, "DELETE /fleet/targetstates/1.2", "nothing is copied only to be deleted")
}

func TestSyncDeploymentManagerRecreateExactDryRun(t *testing.T) {
	f, s := recreateFixture(t)
	s.DryRun = true
	s.DryRunReader = s.Client
	resolution := 1000
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped", PriorityResolution: &resolution,
		RecreateOn:    []string{"priorityResolution"},
		ActiveVersion: "1.1",
		Versions:      ExactList(DeploymentVersionSpec{Version: "1.1", Modules: []map[string]any{softwareModule("1.1")}}),
	}}}}))
	results := dmResults(s)
	assert.Contains(t, results["fleet"].Detail, "copied 2 version(s): 1.0, 1.1; dropped 1 version(s) which are not listed: 1.2")
	assert.Equal(t, ActionPlanned, results["fleet@1.2"].Action)
	assert.Empty(t, f.writes)
}
