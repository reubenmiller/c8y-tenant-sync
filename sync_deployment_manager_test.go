package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/authentication"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// fakeDeploymentManager is a stateful fake of the deployment-admin-api
// microservice: deployments by key with their target states in order of
// creation
type fakeDeploymentManager struct {
	mu          sync.Mutex
	deployments map[string]map[string]any
	order       []string
	states      map[string][]map[string]any
	writes      []string // "METHOD path" of every write, in order
	ifMatch     []string
	unavailable bool
	// refuseGate refuses gate controller and gate configuration updates,
	// like the API does while a step is active
	refuseGate bool
	// refuseVersion is a version whose creation is refused
	refuseVersion string

	// The software repository: the versions of each item, and the
	// configuration items by name (their url)
	software      map[string][]string
	configuration map[string]string
	queries       []string
}

const dmBase = "/service/deployment-admin-api/deployments"

func newFakeDeploymentManager(t *testing.T) (*fakeDeploymentManager, *Syncer) {
	t.Helper()
	f := &fakeDeploymentManager{deployments: map[string]map[string]any{}, states: map[string][]map[string]any{}}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	client, err := api.NewClient(api.ClientOptions{
		BaseURL: server.URL,
		Auth: authentication.AuthOptions{
			Tenant: "t123", Username: "user", Password: "pass",
			AuthType: []authentication.AuthType{authentication.AuthTypeBasic},
		},
		SkipTenantLookup: true,
	})
	require.NoError(t, err)
	return f, &Syncer{Client: client}
}

func (f *fakeDeploymentManager) addDeployment(d map[string]any) {
	d = cloneMap(d)
	if _, ok := d["priorityResolution"]; !ok {
		d["priorityResolution"] = 10000
	}
	if _, ok := d["status"]; !ok {
		d["status"] = "ACTIVE"
	}
	d["gateConfigurationRevision"] = 1
	f.deployments[d["key"].(string)] = d
	f.order = append(f.order, d["key"].(string))
}

func (f *fakeDeploymentManager) addState(key string, s map[string]any) {
	s = cloneMap(s)
	s["deploymentKey"] = key
	f.states[key] = append(f.states[key], s)
	if s["status"] == targetStatePublished {
		f.deployments[key]["activeTargetStateVersion"] = s["version"]
	}
}

func (f *fakeDeploymentManager) state(key, version string) map[string]any {
	for _, s := range f.states[key] {
		if s["version"] == version {
			return s
		}
	}
	return nil
}

func (f *fakeDeploymentManager) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/inventory/") {
		f.serveRepository(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	reply := func(status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if value != nil {
			_ = json.NewEncoder(w).Encode(value)
		}
	}
	notFound := func(code string) {
		reply(404, map[string]any{"error": code, "message": "not found"})
	}
	if f.unavailable {
		notFound("microservice/Not Found")
		return
	}
	if r.Method != http.MethodGet && strings.HasPrefix(r.URL.Path, dmBase) {
		f.writes = append(f.writes, r.Method+" "+strings.TrimPrefix(r.URL.EscapedPath(), dmBase))
		f.ifMatch = append(f.ifMatch, r.Header.Get("If-Match"))
	}

	rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.EscapedPath(), dmBase), "/")
	var parts []string
	if rest != "" {
		for _, p := range strings.Split(rest, "/") {
			unescaped, _ := url.PathUnescape(p)
			parts = append(parts, unescaped)
		}
	}

	switch {
	case len(parts) == 0 && r.Method == http.MethodGet:
		items := []any{}
		for _, key := range f.order {
			if d, ok := f.deployments[key]; ok {
				items = append(items, d)
			}
		}
		reply(200, map[string]any{"deployments": items, "statistics": map[string]any{"currentPage": 1, "pageSize": 2000}})
	case len(parts) == 0 && r.Method == http.MethodPost:
		key := body["key"].(string)
		if _, ok := f.deployments[key]; ok {
			reply(409, map[string]any{"error": "deployment/conflict", "message": "exists"})
			return
		}
		f.addDeployment(body)
		reply(201, f.deployments[key])
	default:
		d, ok := f.deployments[parts[0]]
		if !ok {
			notFound("deployment/notFound")
			return
		}
		key := parts[0]
		switch {
		case len(parts) == 1 && r.Method == http.MethodGet:
			reply(200, d)
		case len(parts) == 1 && r.Method == http.MethodPut:
			_, gateConfiguration := body["gateConfiguration"]
			_, gateController := body["gateController"]
			if f.refuseGate && (gateConfiguration || gateController) {
				reply(409, map[string]any{"error": "deployment/conflict", "message": "a step is active"})
				return
			}
			for k, v := range body {
				d[k] = v
			}
			if _, ok := body["gateConfiguration"]; ok {
				d["gateConfigurationRevision"] = d["gateConfigurationRevision"].(int) + 1
			}
			reply(200, d)
		case len(parts) == 1 && r.Method == http.MethodDelete:
			delete(f.deployments, key)
			delete(f.states, key)
			reply(204, nil)
		case len(parts) == 2 && r.Method == http.MethodGet:
			items := []any{}
			for _, s := range f.states[key] {
				items = append(items, s)
			}
			reply(200, map[string]any{"targetStates": items, "statistics": map[string]any{"currentPage": 1, "pageSize": 200}})
		case len(parts) == 2 && r.Method == http.MethodPost:
			if f.refuseVersion != "" && body["version"] == f.refuseVersion {
				reply(422, map[string]any{"error": "targetState/invalid", "message": "refused"})
				return
			}
			draft, _ := body["draft"].(bool)
			delete(body, "draft")
			body["status"] = targetStatePublished
			if draft {
				body["status"] = targetStateDraft
			}
			f.addState(key, body)
			reply(201, f.state(key, body["version"].(string)))
		case len(parts) >= 3:
			s := f.state(key, parts[2])
			if s == nil {
				notFound("targetState/notFound")
				return
			}
			switch {
			case len(parts) == 3 && r.Method == http.MethodGet:
				reply(200, s)
			case len(parts) == 3 && r.Method == http.MethodPut:
				if s["status"] != targetStateDraft {
					reply(409, map[string]any{"error": "targetState/conflict", "message": "published"})
					return
				}
				for k, v := range body {
					s[k] = v
				}
				reply(200, s)
			case len(parts) == 3 && r.Method == http.MethodDelete:
				if d["activeTargetStateVersion"] == parts[2] {
					reply(409, map[string]any{"error": "targetState/conflict", "message": "active"})
					return
				}
				var kept []map[string]any
				for _, item := range f.states[key] {
					if item["version"] != parts[2] {
						kept = append(kept, item)
					}
				}
				f.states[key] = kept
				reply(204, nil)
			case len(parts) == 4 && (parts[3] == "publish" || parts[3] == "activate"):
				s["status"] = targetStatePublished
				d["activeTargetStateVersion"] = parts[2]
				reply(200, s)
			default:
				notFound("deployment/routeNotFound")
			}
		default:
			notFound("deployment/routeNotFound")
		}
	}
}

func dmResults(s *Syncer) map[string]ChangeResult {
	return resultsByItem(s)
}

func softwareModule(version string) map[string]any {
	return map[string]any{
		"selectionCriteria": []any{},
		"payload": map[string]any{
			"software": []any{map[string]any{"name": "agent", "version": version, "action": "install"}},
		},
	}
}

func TestSyncDeploymentManagerCreatesDeploymentWithVersions(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	resolution := 1000
	spec := &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key:                "linux-fleet",
		Name:               "Linux fleet",
		GateController:     "stepped",
		PriorityResolution: &resolution,
		Status:             "PAUSED",
		GateConfiguration:  map[string]any{"steps": []any{map[string]any{"id": "canary", "threshold": 10}}},
		SafetyConditions:   []DeploymentSafetyConditionSpec{{Type: "MAX_ERROR_RATE", Value: 0.1, Action: "PAUSE"}},
		Versions: AdditiveList(
			DeploymentVersionSpec{Version: "1.0.0", Modules: []map[string]any{softwareModule("1.0.0")}},
			DeploymentVersionSpec{Version: "1.1.0", Draft: true, Modules: []map[string]any{softwareModule("1.1.0")}},
		),
	}}}}

	require.NoError(t, s.SyncDeploymentManager(context.Background(), spec))
	results := dmResults(s)
	assert.Equal(t, ActionCreated, results["linux-fleet"].Action, results["linux-fleet"].Err)
	assert.Equal(t, ActionCreated, results["linux-fleet@1.0.0"].Action)
	assert.Equal(t, "published (becomes the active version)", results["linux-fleet@1.0.0"].Detail)
	assert.Equal(t, "draft", results["linux-fleet@1.1.0"].Detail)

	d := f.deployments["linux-fleet"]
	assert.Equal(t, float64(1000), d["priorityResolution"])
	assert.Equal(t, "PAUSED", d["status"])
	assert.Equal(t, "1.0.0", d["activeTargetStateVersion"])
	assert.Equal(t, []any{map[string]any{"type": "MAX_ERROR_RATE", "value": 0.1, "action": "PAUSE", "enabled": true}}, d["safetyConditions"])
	assert.Equal(t, targetStateDraft, f.state("linux-fleet", "1.1.0")["status"])

	// A second run changes nothing
	s.Results = nil
	f.writes = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), spec))
	assert.Empty(t, f.writes)
	for item, r := range dmResults(s) {
		assert.Equal(t, ActionUnchanged, r.Action, item)
	}
}

func TestSyncDeploymentManagerUpdatesOnlyDeclaredFields(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{
		"key": "linux-fleet", "name": "Old name", "description": "kept", "gateController": "stepped",
		"gateConfiguration": map[string]any{"activeStepId": "canary", "steps": []any{
			map[string]any{"id": "canary", "threshold": 10, "opened": true, "openedAt": "2026-12-01T00:00:00Z"},
		}},
	})

	// The stored gate configuration has the progress of the gate controller
	// on top of the declared values: it is unchanged
	spec := DeploymentSpec{
		Key: "linux-fleet", Name: "Linux fleet", GateController: "stepped",
		GateConfiguration: map[string]any{"steps": []any{map[string]any{"id": "canary", "threshold": 10}}},
	}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	r := dmResults(s)["linux-fleet"]
	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "updated name", r.Detail)
	assert.Equal(t, "kept", f.deployments["linux-fleet"]["description"])
	assert.Equal(t, []string{""}, f.ifMatch, "no gate configuration is written, so no If-Match")

	// A changed step is written with the revision that was read
	s.Results = nil
	f.ifMatch = nil
	spec.GateConfiguration = map[string]any{"steps": []any{map[string]any{"id": "canary", "threshold": 20}}}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	r = dmResults(s)["linux-fleet"]
	assert.Equal(t, "updated gateConfiguration", r.Detail)
	assert.Equal(t, []string{`"1"`}, f.ifMatch)
}

func TestSyncDeploymentManagerPriorityResolutionIsFixed(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})
	resolution := 100
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped", PriorityResolution: &resolution,
	}}}}))
	r := dmResults(s)["fleet"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, "can not be changed after the deployment is created")
	assert.ErrorContains(t, r.Err, "add priorityResolution to recreateOn")
	assert.Empty(t, f.writes)
}

func TestSyncDeploymentManagerVersionLifecycle(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})
	f.addState("fleet", map[string]any{"version": "1.0.0", "status": targetStatePublished, "modules": []any{softwareModule("1.0.0")}})
	f.addState("fleet", map[string]any{"version": "1.1.0", "status": targetStateDraft, "modules": []any{softwareModule("1.1.0-rc")}})
	f.addState("fleet", map[string]any{"version": "0.9.0", "status": targetStatePublished, "modules": []any{}})
	f.deployments["fleet"]["activeTargetStateVersion"] = "1.0.0"

	spec := DeploymentSpec{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		Versions: AdditiveList(
			// published and unchanged
			DeploymentVersionSpec{Version: "1.0.0", Modules: []map[string]any{softwareModule("1.0.0")}},
			// a draft which is updated and stays a draft
			DeploymentVersionSpec{Version: "1.1.0", Draft: true, Modules: []map[string]any{softwareModule("1.1.0")}},
			DeploymentVersionSpec{Version: "0.9.0", State: DeploymentStateAbsent, Modules: []map[string]any{softwareModule("ignored")}},
		),
	}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	results := dmResults(s)
	assert.Equal(t, ActionUnchanged, results["fleet@1.0.0"].Action, results["fleet@1.0.0"].Err)
	assert.Equal(t, ActionUpdated, results["fleet@1.1.0"].Action, results["fleet@1.1.0"].Err)
	assert.Equal(t, "update modules", results["fleet@1.1.0"].Detail)
	assert.Equal(t, ActionDeleted, results["fleet@0.9.0"].Action, results["fleet@0.9.0"].Err)
	assert.Equal(t, targetStateDraft, f.state("fleet", "1.1.0")["status"])

	// Publishing the draft with activeVersion
	s.Results = nil
	spec.ActiveVersion = "1.1.0"
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	r := dmResults(s)["fleet/activeVersion"]
	assert.Equal(t, ActionUpdated, r.Action, r.Err)
	assert.Equal(t, "publish 1.1.0", r.Detail)
	assert.Equal(t, "1.1.0", f.deployments["fleet"]["activeTargetStateVersion"])

	// Rolling back activates the published 1.0.0
	s.Results = nil
	spec.ActiveVersion = "1.0.0"
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	r = dmResults(s)["fleet/activeVersion"]
	assert.Equal(t, "activate 1.0.0 (rollback)", r.Detail)
	assert.Equal(t, "1.0.0", f.deployments["fleet"]["activeTargetStateVersion"])

	// A published version is immutable
	s.Results = nil
	spec.Versions.Items[0].Modules = []map[string]any{softwareModule("1.0.1")}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	r = dmResults(s)["fleet@1.0.0"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, "add the change as a new version")
}

func TestSyncDeploymentManagerExactVersionsKeepTheActiveVersion(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})
	f.addState("fleet", map[string]any{"version": "1.0.0", "status": targetStatePublished, "modules": []any{}})
	f.addState("fleet", map[string]any{"version": "old-draft", "status": targetStateDraft, "modules": []any{}})

	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		Versions: ExactList(DeploymentVersionSpec{Version: "2.0.0", Draft: true}),
	}}}}))
	results := dmResults(s)
	assert.Equal(t, ActionCreated, results["fleet@2.0.0"].Action, results["fleet@2.0.0"].Err)
	assert.Equal(t, ActionDeleted, results["fleet@old-draft"].Action, results["fleet@old-draft"].Err)
	assert.Equal(t, ActionSkipped, results["fleet@1.0.0"].Action)
	assert.NotNil(t, f.state("fleet", "1.0.0"))
	assert.Nil(t, f.state("fleet", "old-draft"))
}

func TestSyncDeploymentManagerDeletesAbsentDeployment(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})

	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{
		{Key: "fleet", State: DeploymentStateAbsent, Name: "kept fields are ignored"},
		{Key: "never-existed", State: DeploymentStateAbsent},
	}}}))
	results := dmResults(s)
	assert.Equal(t, ActionDeleted, results["fleet"].Action, results["fleet"].Err)
	assert.Equal(t, ActionUnchanged, results["never-existed"].Action)
	assert.Empty(t, f.deployments)
}

func TestSyncDeploymentManagerDryRunWritesNothing(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{"key": "fleet", "name": "Old", "gateController": "stepped"})
	s.DryRun = true
	s.DryRunReader = s.Client

	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{
		{Key: "fleet", Name: "Fleet", GateController: "stepped", ActiveVersion: "1.0.0",
			Versions: AdditiveList(DeploymentVersionSpec{Version: "1.0.0", Draft: true})},
		{Key: "new", Name: "New", GateController: "stepped",
			Versions: AdditiveList(DeploymentVersionSpec{Version: "1.0.0"})},
	}}}))
	assert.Empty(t, f.writes)
	results := dmResults(s)
	assert.Equal(t, "update name", results["fleet"].Detail)
	assert.Equal(t, "create draft", results["fleet@1.0.0"].Detail)
	assert.Equal(t, "publish 1.0.0", results["fleet/activeVersion"].Detail)
	assert.Equal(t, "create", results["new"].Detail)
	assert.Equal(t, "create published (becomes the active version)", results["new@1.0.0"].Detail)
	for item, r := range results {
		assert.Equal(t, ActionPlanned, r.Action, item)
	}
}

func TestSyncDeploymentManagerUnavailable(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.unavailable = true
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{
		{Key: "fleet", Name: "Fleet", GateController: "stepped"},
	}}}))
	r := dmResults(s)["fleet"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, "private preview")
	assert.ErrorContains(t, r.Err, "deployment-admin-api")
}

func TestExportDeploymentManager(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{
		"key": "fleet", "name": "Fleet", "gateController": "stepped", "status": "PAUSED", "statusReason": "error rate",
		"gateConfiguration": map[string]any{"activeStepId": "canary", "steps": []any{
			map[string]any{"id": "canary", "threshold": 10, "opened": true, "preconditions": []any{
				map[string]any{"type": "manualApproval", "approvedBy": "admin"},
			}},
		}},
		"safetyConditions": []any{map[string]any{"type": "MAX_ERROR_RATE", "value": 0.2, "action": "STOP", "enabled": false}},
	})
	f.addState("fleet", map[string]any{"version": "1.0.0", "status": targetStatePublished, "modules": []any{softwareModule("1.0.0")}})
	f.addState("fleet", map[string]any{"version": "1.1.0", "status": targetStateDraft, "description": "next", "modules": []any{}})

	spec, err := exportDeploymentManager(context.Background(), s.Client)
	require.NoError(t, err)
	require.Equal(t, 1, spec.Deployments.Len())
	d := spec.Deployments.Items[0]
	assert.Equal(t, "PAUSED", d.Status)
	assert.Equal(t, "error rate", *d.StatusReason)
	assert.Equal(t, "1.0.0", d.ActiveVersion)
	assert.Equal(t, 10000, *d.PriorityResolution)
	assert.Equal(t, map[string]any{"steps": []any{map[string]any{"id": "canary", "threshold": 10, "preconditions": []any{
		map[string]any{"type": "manualApproval"},
	}}}}, d.GateConfiguration, "the gate progress is left out")
	disabled := false
	assert.Equal(t, []DeploymentSafetyConditionSpec{{Type: "MAX_ERROR_RATE", Value: 0.2, Action: "STOP", Enabled: &disabled}}, d.SafetyConditions)
	require.Len(t, d.Versions.Items, 2)
	assert.False(t, d.Versions.Items[0].Draft)
	assert.True(t, d.Versions.Items[1].Draft)
	assert.Equal(t, "next", d.Versions.Items[1].Description)

	// The export validates and applies to the same tenant without changes
	manifest := &Manifest{DeploymentManager: spec}
	assert.Empty(t, validateDeploymentManager(manifest.DeploymentManager))
	raw, err := yaml.Marshal(manifest)
	require.NoError(t, err)
	var reread Manifest
	require.NoError(t, yaml.Unmarshal(raw, &reread))
	require.NoError(t, s.SyncDeploymentManager(context.Background(), reread.DeploymentManager))
	assert.Empty(t, f.writes)

	// Without the Deployment Manager, nothing is exported
	f.unavailable = true
	spec, err = exportDeploymentManager(context.Background(), s.Client)
	require.NoError(t, err)
	assert.Nil(t, spec)
}

func TestValidateDeploymentManager(t *testing.T) {
	resolution := 50
	errs := validateDeploymentManager(&DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{
		{Key: "has.dot", Name: "x", GateController: "stepped"},
		{Key: "a"},
		{Key: "a", Name: "x", GateController: "stepped"},
		{Key: "b", Name: "x", GateController: "stepped", Status: "RUNNING", PriorityResolution: &resolution,
			RecreateOn:       []string{"priorityResolution", "name"},
			SafetyConditions: []DeploymentSafetyConditionSpec{{Type: "MAX_ERROR_RATE", Value: 10, Action: "HALT"}},
			Versions: AdditiveList(
				DeploymentVersionSpec{Version: "latest"},
				DeploymentVersionSpec{Version: "1.0"},
				DeploymentVersionSpec{Version: "1.0"},
				DeploymentVersionSpec{Version: "2.0", State: DeploymentStateAbsent},
			),
			ActiveVersion: "2.0"},
		// An absent entry keeps its other fields without errors
		{Key: "c", State: DeploymentStateAbsent, Status: "RUNNING"},
	}}})
	joined := strings.Join(errs, "\n")
	for _, want := range []string{
		`deployments[0]: key "has.dot" may only contain`,
		"deployments[1]: name is required",
		"deployments[1]: gateController is required",
		`deployments[2]: duplicate deployment key "a"`,
		`deployments[3]: unknown status "RUNNING"`,
		`deployments[3].recreateOn[1]: unknown setting "name": supported values are priorityResolution, gateController, gateConfiguration`,
		"deployments[3].priorityResolution: must be between 100 and 10000",
		`deployments[3].safetyConditions[0]: unknown action "HALT"`,
		"deployments[3].safetyConditions[0]: value 10 is out of range",
		`version "latest" is reserved`,
		`duplicate version "1.0"`,
		`deployments[3].activeVersion: version "2.0" has state absent`,
	} {
		assert.Contains(t, joined, want)
	}
	assert.NotContains(t, joined, "deployments[4]")
}

func TestDeploymentManagerManifestYAML(t *testing.T) {
	var m Manifest
	require.NoError(t, yaml.Unmarshal([]byte(`
deploymentManager:
  deployments:
    - key: linux-fleet
      name: Linux fleet
      gateController: stepped
      activeVersion: 1.0.0
      versions:
        mode: exact
        items:
          - version: 1.0.0
            modules:
              - selectionCriteria: [{key: architecture, op: equals, value: arm64}]
                payload:
                  firmware: {name: image, version: 1.0.0, url: "https://example.com/image"}
`), &m))
	require.Equal(t, 1, m.DeploymentManager.count())
	d := m.DeploymentManager.Deployments.Items[0]
	assert.True(t, d.Versions.Exact())
	assert.Equal(t, "1.0.0", d.Versions.Items[0].Version)
	assert.Empty(t, validateDeploymentManager(m.DeploymentManager))
}

func TestSyncDeploymentManagerRollbackDeletesTheReplacedVersion(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})
	f.addState("fleet", map[string]any{"version": "1.0.0", "status": targetStatePublished, "modules": []any{}})
	f.addState("fleet", map[string]any{"version": "1.1.0", "status": targetStatePublished, "modules": []any{}})
	f.addState("fleet", map[string]any{"version": "1.2.0", "status": targetStatePublished, "modules": []any{}})
	require.Equal(t, "1.2.0", f.deployments["fleet"]["activeTargetStateVersion"])

	// 1.2.0 is active: it is rolled back from first, so both 1.1.0 (absent)
	// and 1.2.0 (not listed) can be deleted in the same run
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped", ActiveVersion: "1.0.0",
		Versions: ExactList(
			DeploymentVersionSpec{Version: "1.0.0"},
			DeploymentVersionSpec{Version: "1.1.0", State: DeploymentStateAbsent},
		),
	}}}}))
	results := dmResults(s)
	assert.Equal(t, ActionUpdated, results["fleet/activeVersion"].Action, results["fleet/activeVersion"].Err)
	assert.Equal(t, ActionDeleted, results["fleet@1.1.0"].Action, results["fleet@1.1.0"].Err)
	assert.Equal(t, ActionDeleted, results["fleet@1.2.0"].Action, results["fleet@1.2.0"].Err)
	assert.Equal(t, "1.0.0", f.deployments["fleet"]["activeTargetStateVersion"])
	assert.Equal(t, []string{
		"POST /fleet/targetstates/1.0.0/activate",
		"DELETE /fleet/targetstates/1.1.0",
		"DELETE /fleet/targetstates/1.2.0",
	}, f.writes)
}

func TestDryRunReadsTenantForDeploymentManager(t *testing.T) {
	manifest := &Manifest{DeploymentManager: &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{Key: "fleet"}}}}}
	assert.True(t, dryRunReadsTenant(manifest, nil))
	assert.True(t, dryRunReadsTenant(manifest, []string{SectionDeploymentManager}))
	assert.False(t, dryRunReadsTenant(manifest, []string{SectionDeviceGroups}))
}

func percentSteps(thresholds ...any) map[string]any {
	steps := make([]any, len(thresholds))
	for i, threshold := range thresholds {
		steps[i] = map[string]any{"id": "step-" + strconv.Itoa(i), "threshold": threshold}
	}
	return map[string]any{"steps": steps}
}

func TestGateConfigurationPercentages(t *testing.T) {
	spec := DeploymentSpec{GateController: "stepped", GateConfiguration: percentSteps("30%", "12.5%", "33.3%", 42, " 100 % ")}
	got := spec.gateConfigurationFor(1000)
	assert.Equal(t, percentSteps(int64(300), int64(125), int64(333), 42, int64(1000)), got)
	// The manifest keeps its percentages
	assert.Equal(t, "30%", spec.GateConfiguration["steps"].([]any)[0].(map[string]any)["threshold"])

	assert.Equal(t, int64(10000), spec.gateConfigurationFor(10000)["steps"].([]any)[4].(map[string]any)["threshold"])

	// Other gate controllers get their configuration as it is
	other := DeploymentSpec{GateController: "custom", GateConfiguration: percentSteps("30%")}
	assert.Equal(t, percentSteps("30%"), other.gateConfigurationFor(1000))
}

func TestSyncDeploymentManagerPercentageThresholds(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	resolution := 1000
	spec := DeploymentSpec{
		Key: "fleet", Name: "Fleet", GateController: "stepped", PriorityResolution: &resolution,
		GateConfiguration: percentSteps("30%", "100%"),
	}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	assert.Equal(t, percentSteps(float64(300), float64(1000)), f.deployments["fleet"]["gateConfiguration"])

	// Unchanged on the next run, also without priorityResolution in the
	// manifest: the existing deployment's resolution is used
	s.Results = nil
	f.writes = nil
	spec.PriorityResolution = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	assert.Empty(t, f.writes)
	assert.Equal(t, ActionUnchanged, dmResults(s)["fleet"].Action)

	// A changed percentage is written as the number of priorities
	s.Results = nil
	spec.GateConfiguration = percentSteps("50%", "100%")
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	assert.Equal(t, "updated gateConfiguration", dmResults(s)["fleet"].Detail)
	assert.Equal(t, percentSteps(float64(500), float64(1000)), f.deployments["fleet"]["gateConfiguration"])

	// A new deployment without priorityResolution gets the API default
	s.Results = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "default", Name: "Default", GateController: "stepped", GateConfiguration: percentSteps("5%"),
	}}}}))
	assert.Equal(t, percentSteps(float64(500)), f.deployments["default"]["gateConfiguration"])
}

func TestValidateGateThresholdPercentages(t *testing.T) {
	errs := validateDeploymentManager(&DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{
		{Key: "ok", Name: "x", GateController: "stepped", GateConfiguration: percentSteps("0%", "30%", 600, "100%")},
		{Key: "range", Name: "x", GateController: "stepped", GateConfiguration: percentSteps("120%", "-1%", "abc", "30")},
		{Key: "other", Name: "x", GateController: "custom", GateConfiguration: percentSteps("30%", 300)},
	}}})
	joined := strings.Join(errs, "\n")
	assert.NotContains(t, joined, "deployments[0]")
	for _, want := range []string{
		`deployments[1].gateConfiguration.steps[0].threshold: "120%" must be a percentage from 0% to 100%`,
		`deployments[1].gateConfiguration.steps[1].threshold: "-1%" must be a percentage from 0% to 100%`,
		`deployments[1].gateConfiguration.steps[2].threshold: "abc" must be a number or a percentage such as 30%`,
		`deployments[1].gateConfiguration.steps[3].threshold: "30" must be a number or a percentage such as 30%`,
		`deployments[2].gateConfiguration.steps[0].threshold: a percentage threshold (30%) needs gateController stepped`,
	} {
		assert.Contains(t, joined, want)
	}
	assert.NotContains(t, joined, "deployments[2].gateConfiguration.steps[1]")
}

func TestGateThresholdPercentageYAML(t *testing.T) {
	var m Manifest
	require.NoError(t, yaml.Unmarshal([]byte(`
deploymentManager:
  deployments:
    - key: fleet
      name: Fleet
      gateController: stepped
      priorityResolution: 1000
      gateConfiguration:
        steps:
          - {id: canary, threshold: 30%}
          - {id: all, threshold: 100%}
`), &m))
	assert.Empty(t, validateDeploymentManager(m.DeploymentManager))
	d := m.DeploymentManager.Deployments.Items[0]
	assert.Equal(t, percentSteps(int64(300), int64(1000))["steps"].([]any)[0].(map[string]any)["threshold"],
		d.gateConfigurationFor(d.creationResolution())["steps"].([]any)[0].(map[string]any)["threshold"])
}

// serveRepository answers the inventory queries of the software and
// configuration repository lookups
func (f *fakeDeploymentManager) serveRepository(w http.ResponseWriter, r *http.Request) {
	reply := func(value any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(value)
	}
	query := r.URL.Query().Get("query") + r.URL.Query().Get("q")
	f.queries = append(f.queries, r.URL.Path+"?"+query)
	stats := map[string]any{"currentPage": 1, "pageSize": 2000}
	items := []any{}
	if id, ok := strings.CutPrefix(r.URL.Path, "/inventory/managedObjects/sw-"); ok {
		reply(map[string]any{"id": "sw-" + id, "name": id, "type": "c8y_Software", "softwareType": "apt"})
		return
	}
	switch {
	case strings.Contains(query, "c8y_SoftwareBinary"):
		for name, versions := range f.software {
			if strings.Contains(query, "bygroupid(sw-"+name+")") {
				for _, v := range versions {
					if want := extractVersionFilter(query, "c8y_Software.version"); want != "" && want != v {
						continue
					}
					items = append(items, map[string]any{"id": "v-" + v, "c8y_Software": map[string]any{
						"version": v, "url": "https://example.com/" + name + "/" + v,
					}})
				}
			}
		}
	case strings.Contains(query, "c8y_Software"):
		for name := range f.software {
			if strings.Contains(query, "'"+name+"'") {
				items = append(items, map[string]any{"id": "sw-" + name, "name": name, "type": "c8y_Software", "softwareType": "apt"})
			}
		}
	case strings.Contains(query, "c8y_ConfigurationDump"):
		for name, url := range f.configuration {
			if strings.Contains(query, "'"+name+"'") {
				items = append(items, map[string]any{"id": "cfg-" + name, "name": name, "type": "c8y_ConfigurationDump", "url": url})
			}
		}
	}
	reply(map[string]any{"managedObjects": items, "statistics": stats})
}

func softwareRef(name, selector string) map[string]any {
	return map[string]any{
		"selectionCriteria": []any{},
		"payload": map[string]any{
			"software": []any{map[string]any{"name": name, "softwareType": "apt", "action": "install", "versionSelector": selector}},
		},
	}
}

func TestSyncDeploymentManagerRepositoryReferences(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.software = map[string][]string{"tedge": {"1.5.0", "1.6.0"}}
	f.configuration = map[string]string{"agent-config": "https://example.com/config/agent"}
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})

	module := softwareRef("tedge", "latest")
	module["payload"].(map[string]any)["configuration"] = []any{
		map[string]any{"name": "agent-config", "type": "agent"},
	}
	spec := DeploymentSpec{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		Versions: AdditiveList(
			DeploymentVersionSpec{Version: "1.0", Modules: []map[string]any{module}},
			DeploymentVersionSpec{Version: "1.1", Draft: true, Modules: []map[string]any{softwareRef("tedge", "latest")}},
		),
	}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	results := dmResults(s)
	require.Equal(t, ActionCreated, results["fleet@1.0"].Action, results["fleet@1.0"].Err)
	assert.Equal(t, "published (becomes the active version); software tedge 1.6.0, configuration agent-config", results["fleet@1.0"].Detail)

	// The references are resolved and the manifest-only keys removed
	payload := f.state("fleet", "1.0")["modules"].([]any)[0].(map[string]any)["payload"].(map[string]any)
	assert.Equal(t, []any{map[string]any{
		"name": "tedge", "version": "1.6.0", "softwareType": "apt", "action": "install", "url": "https://example.com/tedge/1.6.0",
	}}, payload["software"])
	assert.Equal(t, []any{map[string]any{"type": "agent", "url": "https://example.com/config/agent"}}, payload["configuration"])

	// Unchanged while the repository is
	s.Results = nil
	f.writes = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	assert.Empty(t, f.writes)

	// A newer version: the draft follows it, the published version stays
	// as it was published and says so
	s.Results = nil
	f.software["tedge"] = append(f.software["tedge"], "1.7.0")
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	results = dmResults(s)
	assert.Equal(t, ActionUnchanged, results["fleet@1.0"].Action, results["fleet@1.0"].Err)
	assert.Equal(t, "software tedge: 1.7.0 is selected now (published with 1.6.0): add a new version to roll it out", results["fleet@1.0"].Detail)
	assert.Equal(t, ActionUpdated, results["fleet@1.1"].Action, results["fleet@1.1"].Err)
	assert.Equal(t, []string{"PUT /fleet/targetstates/1.1"}, f.writes)
	draft := f.state("fleet", "1.1")["modules"].([]any)[0].(map[string]any)["payload"].(map[string]any)["software"].([]any)[0]
	assert.Equal(t, "1.7.0", draft.(map[string]any)["version"])

	// A changed module of a published version still fails
	s.Results = nil
	spec.Versions.Items[0].Modules = []map[string]any{softwareRef("tedge", "latest")}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	assert.Equal(t, ActionFailed, dmResults(s)["fleet@1.0"].Action)
}

func TestSyncDeploymentManagerReferenceNotFound(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.software = map[string][]string{}
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		Versions: AdditiveList(DeploymentVersionSpec{Version: "1.0", Modules: []map[string]any{softwareRef("missing", "latest")}}),
	}}}}))
	r := dmResults(s)["fleet@1.0"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, "software missing (versionSelector latest)")
	assert.Empty(t, f.writes)
}

// TestSyncDeploymentManagerActiveVersionNotCreated checks that an
// activeVersion which failed to be created in the same run is reported as
// such, instead of with the 404 of looking it up
func TestSyncDeploymentManagerActiveVersionNotCreated(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.software = map[string][]string{}
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		ActiveVersion: "1.0",
		Versions:      AdditiveList(DeploymentVersionSpec{Version: "1.0", Modules: []map[string]any{softwareRef("missing", "latest")}}),
	}}}}))
	results := dmResults(s)
	assert.Equal(t, ActionFailed, results["fleet@1.0"].Action)
	r := results["fleet/activeVersion"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.EqualError(t, r.Err, `version "1.0" could not be created (see fleet@1.0)`)
	assert.Empty(t, f.writes)
}

func TestSyncDeploymentManagerReferencesInDryRun(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.software = map[string][]string{"tedge": {"1.6.0"}}
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})
	s.DryRun = true
	s.DryRunReader = s.Client
	s.Client = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		Versions: AdditiveList(DeploymentVersionSpec{Version: "1.0", Modules: []map[string]any{softwareRef("tedge", "latest")}}),
	}}}}))
	r := dmResults(s)["fleet@1.0"]
	assert.Equal(t, ActionPlanned, r.Action, r.Err)
	assert.Equal(t, "create published (becomes the active version); software tedge 1.6.0", r.Detail)
	assert.Empty(t, f.writes)
}

func TestValidateModuleRefs(t *testing.T) {
	module := func(payload map[string]any) []map[string]any {
		return []map[string]any{{"selectionCriteria": []any{}, "payload": payload}}
	}
	errs := validateDeploymentManager(&DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		Versions: AdditiveList(
			DeploymentVersionSpec{Version: "ok", Modules: module(map[string]any{
				"firmware": map[string]any{"name": "image", "versionSelector": "^1.0", "includePrereleases": true},
				"software": []any{
					map[string]any{"name": "tedge", "versionSelector": "1.0"},
					map[string]any{"name": "nightly-build", "versionSelector": "=nightly"},
					map[string]any{"name": "plain", "version": "latest"},
				},
				"configuration": []any{
					map[string]any{"name": "cfg", "type": "agent"},
					map[string]any{"type": "agent", "url": "https://example.com/cfg"},
				},
			})},
			DeploymentVersionSpec{Version: "bad", Modules: module(map[string]any{
				"firmware": map[string]any{"versionSelector": "latest", "version": "1.0"},
				"software": []any{
					map[string]any{"name": "a", "versionSelector": "not a selector"},
					map[string]any{"name": "b", "version": "1", "fromRepository": true},
					map[string]any{"name": "c", "version": "1", "includePrereleases": true},
					map[string]any{"name": "d", "versionSelector": 1},
				},
				"configuration": []any{map[string]any{"name": "cfg", "versionSelector": "latest"}},
			})},
		),
	}}}})
	joined := strings.Join(errs, "\n")
	assert.NotContains(t, joined, "versions[0]")
	for _, want := range []string{
		"versions[1].modules.0.payload.firmware: name is required",
		"versions[1].modules.0.payload.firmware: version and versionSelector are mutually exclusive",
		"versions[1].modules.0.payload.software.0: versionSelector:",
		"versions[1].modules.0.payload.software.1: fromRepository is no longer supported",
		"versions[1].modules.0.payload.software.2: includePrereleases needs versionSelector",
		"versions[1].modules.0.payload.software.3: versionSelector must be a string",
		"versions[1].modules.0.payload.configuration.0: versionSelector is only supported for firmware and software",
	} {
		assert.Contains(t, joined, want)
	}
}

func TestSyncDeploymentManagerExactVersionReference(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.software = map[string][]string{"tedge": {"1.5.0", "1.6.0"}}
	f.addDeployment(map[string]any{"key": "fleet", "name": "Fleet", "gateController": "stepped"})
	spec := DeploymentSpec{Key: "fleet", Name: "Fleet", GateController: "stepped",
		Versions: AdditiveList(DeploymentVersionSpec{Version: "1.0", Modules: []map[string]any{softwareRef("tedge", "1.5.0")}})}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	r := dmResults(s)["fleet@1.0"]
	require.Equal(t, ActionCreated, r.Action, r.Err)
	assert.Contains(t, r.Detail, "software tedge 1.5.0")

	// A pinned version is not newer when the repository is
	s.Results = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	assert.Equal(t, "", dmResults(s)["fleet@1.0"].Detail)
}

func TestGateConfigurationDurations(t *testing.T) {
	for value, want := range map[string]string{
		"5m": "PT5M", "30s": "PT30S", "1h30m": "PT1H30M", "2d": "P2D", "1d12h": "P1DT12H",
		"0s": "PT0S", "90m": "PT1H30M", "1.5s": "PT1.5S", "PT5M": "PT5M", "P1D": "P1D",
	} {
		spec := DeploymentSpec{GateController: "stepped", GateConfiguration: map[string]any{"steps": []any{
			map[string]any{"id": "a", "threshold": 10, "preconditions": []any{map[string]any{"type": "minTimeInStep", "value": value}}},
		}}}
		got := spec.gateConfigurationFor(1000)["steps"].([]any)[0].(map[string]any)["preconditions"].([]any)[0].(map[string]any)["value"]
		assert.Equal(t, want, got, value)
	}

	errs := validateDeploymentManager(&DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{
		{Key: "a", Name: "x", GateController: "stepped", GateConfiguration: map[string]any{"steps": []any{
			map[string]any{"id": "s", "threshold": 10, "preconditions": []any{
				map[string]any{"type": "minTimeInStep", "value": "5m"},
				map[string]any{"type": "minTimeInStep", "value": "five minutes"},
				map[string]any{"type": "minSuccessRate", "value": 0.8},
			}},
		}}},
		{Key: "b", Name: "x", GateController: "custom", GateConfiguration: map[string]any{"steps": []any{
			map[string]any{"id": "s", "preconditions": []any{map[string]any{"type": "minTimeInStep", "value": "5m"}}},
		}}},
	}}})
	joined := strings.Join(errs, "\n")
	assert.Contains(t, joined, `deployments[0].gateConfiguration.steps[0].preconditions[1].value: "five minutes" must be an ISO 8601 duration`)
	assert.Contains(t, joined, "deployments[1].gateConfiguration.steps[0].preconditions[0].value: a duration such as 5m needs gateController stepped")
	assert.NotContains(t, joined, "preconditions[0].value: \"5m\"")
}

func TestSyncDeploymentManagerDurationsAreIdempotent(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	spec := DeploymentSpec{Key: "fleet", Name: "Fleet", GateController: "stepped", GateConfiguration: map[string]any{"steps": []any{
		map[string]any{"id": "canary", "threshold": "30%", "preconditions": []any{map[string]any{"type": "minTimeInStep", "value": "5m"}}},
	}}}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	stored := f.deployments["fleet"]["gateConfiguration"].(map[string]any)["steps"].([]any)[0].(map[string]any)
	assert.Equal(t, "PT5M", stored["preconditions"].([]any)[0].(map[string]any)["value"])
	assert.Equal(t, float64(3000), stored["threshold"])

	s.Results = nil
	f.writes = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{spec}}}))
	assert.Empty(t, f.writes)
}

func TestSyncDeploymentManagerUnresolvedReferencesInDryRun(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.software = map[string][]string{}
	s.DryRun = true
	s.DryRunReader = s.Client
	s.Client = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Items: []DeploymentSpec{{
		Key: "fleet", Name: "Fleet", GateController: "stepped",
		Versions: AdditiveList(DeploymentVersionSpec{Version: "1.0", Modules: []map[string]any{softwareRef("synced-later", "latest")}}),
	}}}}))
	r := dmResults(s)["fleet@1.0"]
	assert.Equal(t, ActionPlanned, r.Action, r.Err)
	assert.Contains(t, r.Detail, "repository references are resolved when the manifest is applied")
	assert.Contains(t, r.Detail, "software synced-later")
}

func TestSyncDeploymentManagerExactDeployments(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	f.addDeployment(map[string]any{"key": "kept", "name": "Kept", "gateController": "stepped"})
	f.addDeployment(map[string]any{"key": "unlisted", "name": "Unlisted", "gateController": "stepped"})
	f.addState("unlisted", map[string]any{"version": "1.0", "status": targetStatePublished, "modules": []any{}})

	// Additive (the default): the unlisted deployment is kept
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{
		Deployments: AdditiveList(DeploymentSpec{Key: "kept", Name: "Kept", GateController: "stepped"}),
	}))
	assert.Contains(t, f.deployments, "unlisted")

	// Dry run of mode exact plans the delete
	s.Results = nil
	s.DryRun, s.DryRunReader = true, s.Client
	exact := &DeploymentManagerSpec{Deployments: ExactList(
		DeploymentSpec{Key: "kept", Name: "Kept", GateController: "stepped"},
		DeploymentSpec{Key: "new", Name: "New", GateController: "stepped"},
	)}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), exact))
	r := dmResults(s)["unlisted"]
	assert.Equal(t, ActionPlanned, r.Action)
	assert.Equal(t, "not listed, mode exact: delete (with all its versions)", r.Detail)
	assert.Empty(t, f.writes)

	// Mode exact deletes it, after the listed deployments are synced
	s.Results = nil
	s.DryRun, s.DryRunReader = false, nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), exact))
	results := dmResults(s)
	assert.Equal(t, ActionUnchanged, results["kept"].Action, results["kept"].Err)
	assert.Equal(t, ActionCreated, results["new"].Action, results["new"].Err)
	assert.Equal(t, ActionDeleted, results["unlisted"].Action, results["unlisted"].Err)
	assert.Equal(t, "not listed, mode exact", results["unlisted"].Detail)
	assert.Equal(t, []string{"POST ", "DELETE /unlisted"}, f.writes)
	assert.NotContains(t, f.deployments, "unlisted")

	// An empty exact list deletes every deployment
	s.Results = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ExactList[DeploymentSpec]()}))
	assert.Empty(t, f.deployments)
}

func TestDeploymentManagerExactYAMLAndMerge(t *testing.T) {
	var m Manifest
	require.NoError(t, yaml.Unmarshal([]byte(`
deploymentManager:
  deployments:
    mode: exact
    items:
      - {key: fleet, name: Fleet, gateController: stepped}
      - {key: fleet, name: Again, gateController: stepped}
      - {key: other}
`), &m))
	assert.True(t, m.DeploymentManager.Deployments.Exact())
	assert.True(t, m.DeploymentManager.active())
	joined := strings.Join(validateDeploymentManager(m.DeploymentManager), "\n")
	assert.Contains(t, joined, `deploymentManager.deployments.items[1]: duplicate deployment key "fleet"`)
	assert.Contains(t, joined, "deploymentManager.deployments.items[2]: name is required")

	bad := &DeploymentManagerSpec{Deployments: ManagedList[DeploymentSpec]{Mode: "replace"}}
	assert.Contains(t, strings.Join(validateDeploymentManager(bad), "\n"), `deploymentManager.deployments.mode: unknown mode "replace"`)

	// An include keeps the mode of the later file when it sets one
	base := &DeploymentManagerSpec{Deployments: ExactList(DeploymentSpec{Key: "a"})}
	over := &DeploymentManagerSpec{Deployments: AdditiveList(DeploymentSpec{Key: "b"})}
	merged := mergeDeploymentManager(base, over)
	assert.True(t, merged.Deployments.Exact())
	assert.Equal(t, 2, merged.Deployments.Len())

	// An empty exact list is something to sync; an empty plain list is not
	assert.True(t, (&DeploymentManagerSpec{Deployments: ExactList[DeploymentSpec]()}).active())
	assert.False(t, (&DeploymentManagerSpec{}).active())
}

func TestDeploymentManagerEmptyExactWarning(t *testing.T) {
	m := &Manifest{DeploymentManager: &DeploymentManagerSpec{Deployments: ExactList[DeploymentSpec]()}}
	assert.Contains(t, strings.Join(m.UserWarnings(), "\n"), "deploymentManager.deployments: mode exact without items deletes every deployment")
	m.DeploymentManager.Deployments = ExactList(DeploymentSpec{Key: "fleet"})
	assert.Empty(t, m.UserWarnings())
}

func addOldDeployment(f *fakeDeploymentManager) {
	f.addDeployment(map[string]any{
		"key": "old", "name": "Old", "description": "the fleet", "gateController": "stepped",
		"priorityResolution": 1000, "status": "PAUSED", "statusReason": "on hold",
		"gateConfiguration": map[string]any{"activeStepId": "canary", "steps": []any{
			map[string]any{"id": "canary", "threshold": 10, "opened": true},
		}},
		"safetyConditions": []any{map[string]any{"type": "MAX_ERROR_RATE", "value": 0.2, "action": "STOP", "enabled": true}},
	})
	f.addState("old", map[string]any{"version": "1.0", "status": targetStatePublished, "description": "first", "modules": []any{softwareModule("1.0")}})
	f.addState("old", map[string]any{"version": "1.1", "status": targetStatePublished, "modules": []any{softwareModule("1.1")}})
	f.addState("old", map[string]any{"version": "2.0", "status": targetStateDraft, "modules": []any{softwareModule("2.0-rc")}})
	f.deployments["old"]["activeTargetStateVersion"] = "1.0" // rolled back
}

func TestSyncDeploymentManagerRename(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	addOldDeployment(f)
	spec := DeploymentSpec{
		Key: "new", RenamedFrom: []string{"old"}, Name: "New", GateController: "stepped",
		Versions: AdditiveList(DeploymentVersionSpec{Version: "2.0", Draft: true, Modules: []map[string]any{softwareModule("2.0")}}),
	}
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: AdditiveList(spec)}))
	results := dmResults(s)
	r := results["new"]
	require.Equal(t, ActionCreated, r.Action, r.Err)
	assert.Equal(t, "renamed from old (copied 2 version(s): 1.0, 1.1); devices which poll old must poll new to take part in the rollout", r.Detail)
	assert.Equal(t, ActionDeleted, results["old"].Action, results["old"].Err)
	assert.Equal(t, "renamed to new", results["old"].Detail)
	assert.NotContains(t, f.deployments, "old")

	// The settings the manifest leaves out are kept, without the gate progress
	d := f.deployments["new"]
	assert.Equal(t, "New", d["name"])
	assert.Equal(t, "the fleet", d["description"])
	assert.Equal(t, float64(1000), d["priorityResolution"])
	assert.Equal(t, "PAUSED", d["status"])
	assert.Equal(t, "on hold", d["statusReason"])
	assert.Equal(t, map[string]any{"steps": []any{map[string]any{"id": "canary", "threshold": float64(10)}}}, d["gateConfiguration"])
	assert.Equal(t, []any{map[string]any{"type": "MAX_ERROR_RATE", "value": 0.2, "action": "STOP", "enabled": true}}, d["safetyConditions"])

	// The versions are copied (the manifest's draft wins) and the old
	// active version stays active
	assert.Equal(t, "first", f.state("new", "1.0")["description"])
	assert.Equal(t, targetStatePublished, f.state("new", "1.1")["status"])
	assert.Equal(t, targetStateDraft, f.state("new", "2.0")["status"])
	draft := f.state("new", "2.0")["modules"].([]any)[0].(map[string]any)["payload"].(map[string]any)["software"].([]any)[0]
	assert.Equal(t, "2.0", draft.(map[string]any)["version"])
	assert.Equal(t, "1.0", d["activeTargetStateVersion"])

	// A second run has nothing to do
	s.Results = nil
	f.writes = nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: AdditiveList(spec)}))
	assert.Empty(t, f.writes)
}

func TestSyncDeploymentManagerRenameWhenTheNewKeyExists(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	addOldDeployment(f)
	f.addDeployment(map[string]any{"key": "new", "name": "New", "gateController": "stepped"})

	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: ExactList(DeploymentSpec{
		Key: "new", RenamedFrom: []string{"old", "never-existed"}, Name: "New", GateController: "stepped",
	})}))
	results := dmResults(s)
	assert.Equal(t, ActionUnchanged, results["new"].Action, results["new"].Err)
	assert.Equal(t, ActionDeleted, results["old"].Action, results["old"].Err)
	assert.Equal(t, "renamed to new, which exists already", results["old"].Detail)
	// Deleted once, not again by mode exact
	assert.Equal(t, []string{"DELETE /old"}, f.writes)
}

func TestSyncDeploymentManagerRenameAmbiguous(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	addOldDeployment(f)
	f.addDeployment(map[string]any{"key": "older", "name": "Older", "gateController": "stepped"})
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: AdditiveList(DeploymentSpec{
		Key: "new", RenamedFrom: []string{"older", "old"}, Name: "New", GateController: "stepped",
	})}))
	r := dmResults(s)["new"]
	assert.Equal(t, ActionFailed, r.Action)
	assert.ErrorContains(t, r.Err, "several previous keys exist (older, old)")
	assert.Empty(t, f.writes)
}

func TestSyncDeploymentManagerRenameDryRun(t *testing.T) {
	f, s := newFakeDeploymentManager(t)
	addOldDeployment(f)
	s.DryRun, s.DryRunReader, s.Client = true, s.Client, nil
	require.NoError(t, s.SyncDeploymentManager(context.Background(), &DeploymentManagerSpec{Deployments: AdditiveList(DeploymentSpec{
		Key: "new", RenamedFrom: []string{"old"}, Name: "New", GateController: "stepped",
	})}))
	assert.Empty(t, f.writes)
	results := dmResults(s)
	for item, r := range results {
		assert.Equal(t, ActionPlanned, r.Action, "%s: %v", item, r.Err)
	}
	assert.Equal(t, "create, renamed from old (copied 3 version(s): 1.0, 1.1, 2.0); 1.0 stays the active version; devices which poll old must poll new to take part in the rollout", results["new"].Detail)
	assert.Equal(t, "delete (renamed to new)", results["old"].Detail)
}

func TestValidateDeploymentRenamedFrom(t *testing.T) {
	errs := validateDeploymentManager(&DeploymentManagerSpec{Deployments: AdditiveList(
		DeploymentSpec{Key: "a", Name: "A", GateController: "stepped", RenamedFrom: []string{"a", "bad.key", "shared"}},
		DeploymentSpec{Key: "b", Name: "B", GateController: "stepped", RenamedFrom: []string{"shared"}},
		DeploymentSpec{Key: "c", Name: "C", GateController: "stepped", RenamedFrom: []string{"d"}},
		DeploymentSpec{Key: "d", Name: "D", GateController: "stepped"},
		// absent entries may keep their fields
		DeploymentSpec{Key: "e", State: DeploymentStateAbsent, RenamedFrom: []string{"e"}},
	)})
	joined := strings.Join(errs, "\n")
	for _, want := range []string{
		`deployments[0].renamedFrom[0]: "a" is the key of the deployment itself`,
		`deployments[0].renamedFrom[1]: key "bad.key" may only contain`,
		`deployments[1].renamedFrom[0]: "shared" is a previous key of deployment "a" too`,
		`deployments[3]: key "d" is a previous key of deployment "c" (renamedFrom), which would delete it`,
	} {
		assert.Contains(t, joined, want)
	}
	assert.NotContains(t, joined, "deployments[4]")
}
