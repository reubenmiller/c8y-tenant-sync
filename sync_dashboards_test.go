package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// typeDashboard is a device type dashboard as the UI stores it, with a
// device of the tenant (enriched with its fragments, as the UI saves it)
func typeDashboard(name, deviceType string, settings map[string]any) map[string]any {
	device := map[string]any{"id": "4711", "name": "secret-device", "c8y_Hardware": map[string]any{"serialNumber": "sn1"}}
	content := map[string]any{
		"name": name, "deviceType": true, "deviceTypeValue": deviceType,
		"icon": "th", "priority": float64(5000), "columns": float64(24), "widgetMargin": float64(15),
		"classes":            map[string]any{"dashboard-theme-light": true},
		"created":            "2026-12-01T00:00:00Z",
		"author":             "someone@example.com",
		"historyDescription": map[string]any{"changeType": "update"},
		"children": map[string]any{
			"0123": map[string]any{
				"id": "0123", "componentId": "Data points graph", "title": "CPU",
				"_x": float64(0), "_y": float64(0), "_width": float64(12), "_height": float64(4),
				"config": map[string]any{
					"device": device,
					"empty":  []any{},
					"datapoints": []any{map[string]any{
						"__target": device, "__template": "99", "fragment": "cpu", "series": "load", "color": nil,
						"label": "cost in $USD",
					}},
				},
			},
			"456": map[string]any{
				"id": "456", "componentId": "Recent Alarms", "title": "Alarms",
				"_x": float64(12), "_y": float64(0), "_width": float64(12), "_height": float64(4),
				"config": map[string]any{"device": device},
			},
		},
	}
	for key, value := range settings {
		if value == nil {
			delete(content, key)
			continue
		}
		content[key] = value
	}
	return map[string]any{
		"name":                             name,
		"c8y_Dashboard":                    content,
		"c8y_Dashboard!type!" + deviceType: map[string]any{},
		"c8y_Global":                       map[string]any{},
		"c8y_AppliedToApplications":        []any{"cockpit-application-key"},
		"c8y_DashboardHistory":             []any{map[string]any{"name": "old"}},
	}
}

// widgetsOf returns the widgets of a stored dashboard or a request body
func widgetsOf(t *testing.T, object map[string]any) map[string]any {
	t.Helper()
	widgets, ok := object["c8y_Dashboard"].(map[string]any)["children"].(map[string]any)
	require.True(t, ok)
	return widgets
}

func withWidget(object map[string]any, id string, widget map[string]any) map[string]any {
	object["c8y_Dashboard"].(map[string]any)["children"].(map[string]any)[id] = widget
	return object
}

func imageWidget() map[string]any {
	return map[string]any{"id": "789", "componentId": "Image", "title": "Logo", "config": map[string]any{"imageBinaryId": "555"}}
}

func minimalDashboard() map[string]any {
	return map[string]any{
		"columns": 24,
		"children": map[string]any{
			"1": map[string]any{
				"componentId": "Recent Alarms", "title": "Alarms", "_x": 0, "_y": 0, "_width": 12, "_height": 4,
				"config": map[string]any{"device": map[string]any{}},
			},
		},
	}
}

func syncDashboards(t *testing.T, inv *fakeInventory, specs ...DashboardSpec) *Syncer {
	t.Helper()
	s := inv.syncer(t)
	require.NoError(t, s.SyncDashboards(context.Background(), specs, nil))
	return s
}

func updateBodies(f *fakeC8y) []map[string]any {
	var bodies []map[string]any
	for _, req := range f.Requests(http.MethodPut, "/inventory/managedObjects") {
		bodies = append(bodies, req.Body)
	}
	return bodies
}

func TestSyncDashboardsCreates(t *testing.T) {
	inv := newFakeInventory(t)
	// Same name, but another device type, and not a type dashboard
	inv.add("1", typeDashboard("Overview", "other", nil))
	notTyped := typeDashboard("Overview", "thin-edge.io", nil)
	notTyped["c8y_Dashboard!type!thin-edge.io"] = nil
	inv.add("2", notTyped)
	spec := DashboardSpec{
		Name: "Overview", DeviceType: "thin-edge.io",
		Applications: []string{"cockpit-application-key"},
		Dashboard:    minimalDashboard(),
	}

	s := syncDashboards(t, inv, spec)
	result := resultFor(t, s, SectionDashboards)
	assert.Equal(t, ActionCreated, result.Action, "%+v", result)
	assert.Equal(t, "Overview [thin-edge.io]", result.Item)

	bodies := createRequests(inv.f)
	require.Len(t, bodies, 1)
	body := bodies[0]
	assert.Equal(t, "Overview", body["name"])
	assert.Equal(t, map[string]any{}, body["c8y_Dashboard!type!thin-edge.io"])
	assert.Equal(t, map[string]any{}, body["c8y_Global"])
	assert.Equal(t, []any{"cockpit-application-key"}, body["c8y_AppliedToApplications"])
	assert.Contains(t, body, SyncToolFragment)
	assert.Equal(t, map[string]any{
		"name": "Overview", "deviceType": true, "deviceTypeValue": "thin-edge.io",
		"icon": "th", "priority": float64(5000), "columns": float64(24),
		"children": map[string]any{"1": map[string]any{
			"id": "1", "componentId": "Recent Alarms", "title": "Alarms",
			"_x": float64(0), "_y": float64(0), "_width": float64(12), "_height": float64(4),
			"config": map[string]any{"device": map[string]any{"id": "0", "name": "viewed device"}},
		}},
	}, body["c8y_Dashboard"])

	again := syncDashboards(t, inv, spec)
	assert.Equal(t, ActionUnchanged, resultFor(t, again, SectionDashboards).Action)
	assert.Empty(t, updateBodies(inv.f))
	assert.Len(t, createRequests(inv.f), 1)
}

func TestSyncDashboardsUpdatesOnlyDeclaredSettings(t *testing.T) {
	inv := newFakeInventory(t)
	inv.add("1", typeDashboard("Overview", "tedge", map[string]any{"dashboardState": map[string]any{"interval": "1h"}}))

	s := syncDashboards(t, inv, DashboardSpec{
		Name: "Overview", DeviceType: "tedge",
		Dashboard: map[string]any{
			"priority": 5000,
			// Replaced as a whole: the other theme does not remain
			"classes": map[string]any{"dashboard-theme-dark": true},
		},
	})
	result := resultFor(t, s, SectionDashboards)
	assert.Equal(t, ActionUpdated, result.Action, "%+v", result)
	assert.Equal(t, "updated classes", result.Detail)

	bodies := updateBodies(inv.f)
	require.Len(t, bodies, 1)
	content := bodies[0]["c8y_Dashboard"].(map[string]any)
	assert.Equal(t, map[string]any{"dashboard-theme-dark": true}, content["classes"])
	assert.Equal(t, float64(15), content["widgetMargin"])
	assert.Equal(t, map[string]any{"interval": "1h"}, content["dashboardState"])
	assert.Len(t, content["children"], 2)
	// The update is a new version, so the UI can restore the previous one
	assert.Equal(t, "tenant-sync", content["author"])
	assert.Equal(t, map[string]any{"changeType": "update", "dashboardSettingChanges": []any{"classes"}}, content["historyDescription"])
	assert.Equal(t, []any{content, map[string]any{"name": "old"}}, bodies[0]["c8y_DashboardHistory"])
	assert.NotContains(t, bodies[0], "c8y_AppliedToApplications")
}

func TestSyncDashboardsHistory(t *testing.T) {
	spec := DashboardSpec{Name: "Overview", DeviceType: "tedge", Dashboard: map[string]any{"icon": "gear"}}
	inv := newFakeInventory(t)
	inv.add("1", typeDashboard("Overview", "tedge", nil))
	var versions []any
	for i := range 10 {
		versions = append(versions, map[string]any{"name": i})
	}
	inv.get("1")["c8y_DashboardHistory"] = versions
	syncDashboards(t, inv, spec)
	history := updateBodies(inv.f)[0]["c8y_DashboardHistory"].([]any)
	require.Len(t, history, 10, "the UI keeps 10 versions")
	assert.Equal(t, "gear", history[0].(map[string]any)["icon"])
	assert.Equal(t, map[string]any{"name": float64(8)}, history[9])

	// Without versions, none is added
	inv = newFakeInventory(t)
	inv.add("1", typeDashboard("Overview", "tedge", nil))
	delete(inv.get("1"), "c8y_DashboardHistory")
	syncDashboards(t, inv, spec)
	assert.NotContains(t, updateBodies(inv.f)[0], "c8y_DashboardHistory")
}

func TestSyncDashboardsReplacesWidgets(t *testing.T) {
	inv := newFakeInventory(t)
	inv.add("1", withWidget(typeDashboard("Overview", "tedge", nil), "789", imageWidget()))

	s := syncDashboards(t, inv, DashboardSpec{Name: "Overview", DeviceType: "tedge", Dashboard: minimalDashboard()})
	assert.Equal(t, "updated widgets", resultFor(t, s, SectionDashboards).Detail)

	bodies := updateBodies(inv.f)
	require.Len(t, bodies, 1)
	widgets := widgetsOf(t, bodies[0])
	assert.Len(t, widgets, 2)
	assert.Contains(t, widgets, "1")
	assert.Equal(t, "555", widgets["789"].(map[string]any)["config"].(map[string]any)["imageBinaryId"],
		"a widget the manifest can't declare is kept")
}

func TestSyncDashboardsColumnsBelongToWidgets(t *testing.T) {
	inv := newFakeInventory(t)
	inv.add("1", typeDashboard("Overview", "tedge", nil))
	content := minimalDashboard()
	delete(content, "columns")
	spec := DashboardSpec{Name: "Overview", DeviceType: "tedge", Dashboard: content}

	s := syncDashboards(t, inv, spec)
	assert.Equal(t, "updated columns, widgets", resultFor(t, s, SectionDashboards).Detail)
	assert.NotContains(t, updateBodies(inv.f)[0]["c8y_Dashboard"], "columns",
		"without columns the widgets are placed on 12 columns")
	assert.Equal(t, ActionUnchanged, resultFor(t, syncDashboards(t, inv, spec), SectionDashboards).Action)
}

func TestSyncDashboardsApplications(t *testing.T) {
	inv := newFakeInventory(t)
	inv.add("1", typeDashboard("Overview", "tedge", map[string]any{}))
	inv.get("1")["c8y_AppliedToApplications"] = []any{"b", "a"}

	spec := DashboardSpec{Name: "Overview", DeviceType: "tedge", Dashboard: map[string]any{}, Applications: []string{"a", "b"}}
	assert.Equal(t, ActionUnchanged, resultFor(t, syncDashboards(t, inv, spec), SectionDashboards).Action, "the order does not matter")

	spec.Applications = []string{"a"}
	assert.Equal(t, "updated applications", resultFor(t, syncDashboards(t, inv, spec), SectionDashboards).Detail)
	bodies := updateBodies(inv.f)
	require.Len(t, bodies, 1)
	assert.Equal(t, []any{"a"}, bodies[0]["c8y_AppliedToApplications"])
	assert.NotContains(t, bodies[0], "c8y_Dashboard")
}

func TestSyncDashboardsDuplicatesFail(t *testing.T) {
	inv := newFakeInventory(t)
	inv.add("7", typeDashboard("Overview", "tedge", nil))
	inv.add("3", typeDashboard("Overview", "tedge", nil))
	for _, state := range []string{"", DashboardStateAbsent} {
		s := syncDashboards(t, inv, DashboardSpec{Name: "Overview", DeviceType: "tedge", State: state, Dashboard: map[string]any{}})
		assert.ErrorContains(t, resultFor(t, s, SectionDashboards).Err, `2 dashboards named "Overview" for the device type "tedge" (ids: 3, 7)`)
	}
	assert.Empty(t, deletedIDs(inv.f))
	assert.Empty(t, updateBodies(inv.f))
}

func TestSyncDashboardsAbsent(t *testing.T) {
	inv := newFakeInventory(t)
	inv.add("1", typeDashboard("Overview", "tedge", nil))
	inv.add("2", typeDashboard("Overview", "other", nil))

	s := syncDashboards(t, inv,
		// The source does not exist, but is ignored
		DashboardSpec{Name: "Overview", DeviceType: "tedge", State: DashboardStateAbsent, Source: &Source{Path: "missing.json"}},
		DashboardSpec{Name: "Missing", DeviceType: "tedge", State: DashboardStateAbsent},
	)
	assert.Equal(t, []ChangeResult{
		{Section: SectionDashboards, Item: "Overview [tedge]", Action: ActionDeleted},
		{Section: SectionDashboards, Item: "Missing [tedge]", Action: ActionUnchanged, Detail: "absent"},
	}, s.Results)
	assert.Equal(t, []string{"1"}, deletedIDs(inv.f))
}

func TestSyncDashboardsDryRun(t *testing.T) {
	inv := newFakeInventory(t)
	inv.add("1", typeDashboard("Same", "tedge", nil))
	inv.add("2", typeDashboard("Changed", "tedge", nil))
	inv.add("3", typeDashboard("Gone", "tedge", nil))
	specs := []DashboardSpec{
		{Name: "Same", DeviceType: "tedge", Dashboard: map[string]any{"icon": "th"}},
		{Name: "Changed", DeviceType: "tedge", Dashboard: map[string]any{"icon": "gear"}, Applications: []string{"x"}},
		{Name: "New", DeviceType: "tedge", Dashboard: map[string]any{}},
		{Name: "Remote", DeviceType: "tedge", Source: &Source{URL: "https://example.com/dashboard.json"}},
		{Name: "Gone", DeviceType: "tedge", State: DashboardStateAbsent},
	}

	s := inv.syncer(t)
	s.DryRun, s.DryRunReader = true, inv.f.Client()
	require.NoError(t, s.SyncDashboards(context.Background(), specs, nil))
	remote := ChangeResult{Section: SectionDashboards, Item: "Remote [tedge]", Action: ActionPlanned, Detail: "ensure dashboard from dashboard.json (not downloaded in dry-run)"}
	assert.Equal(t, []ChangeResult{
		{Section: SectionDashboards, Item: "Same [tedge]", Action: ActionUnchanged},
		{Section: SectionDashboards, Item: "Changed [tedge]", Action: ActionPlanned, Detail: "update applications, icon"},
		{Section: SectionDashboards, Item: "New [tedge]", Action: ActionPlanned, Detail: "create"},
		remote,
		{Section: SectionDashboards, Item: "Gone [tedge]", Action: ActionPlanned, Detail: "delete"},
	}, s.Results)

	offline := inv.syncer(t)
	offline.DryRun = true
	require.NoError(t, offline.SyncDashboards(context.Background(), specs[2:], nil))
	assert.Equal(t, []ChangeResult{
		{Section: SectionDashboards, Item: "New [tedge]", Action: ActionPlanned, Detail: "ensure dashboard"},
		remote,
		{Section: SectionDashboards, Item: "Gone [tedge]", Action: ActionPlanned, Detail: "delete if it exists"},
	}, offline.Results)

	assert.Empty(t, updateBodies(inv.f))
	assert.Empty(t, createRequests(inv.f))
	assert.Empty(t, deletedIDs(inv.f))

	assert.True(t, dryRunReadsTenant(&Manifest{Dashboards: specs}, nil))
	assert.False(t, dryRunReadsTenant(&Manifest{Dashboards: specs}, []string{SectionSmartGroups}))
}

func TestSyncDashboardsFromFile(t *testing.T) {
	stored := typeDashboard("Overview", "tedge", nil)
	exported, err := json.Marshal(stored["c8y_Dashboard"])
	require.NoError(t, err)
	object, err := json.Marshal(stored)
	require.NoError(t, err)

	for name, content := range map[string][]byte{
		"ui-export.json":      exported,
		"managed-object.json": object,
		"dashboard.yaml":      []byte("icon: th\ncolumns: 24\nchildren:\n  0123: {componentId: Image, title: $HOME, config: {device: {id: 5}}}\n"),
	} {
		t.Run(name, func(t *testing.T) {
			inv := newFakeInventory(t)
			s := inv.syncer(t)
			writeFile(t, s.Resolver.BaseDir, name, content)
			// The entry decides the name and device type, not the file
			spec := DashboardSpec{Name: "Copy", DeviceType: "gateway", Source: &Source{Path: name}}
			require.NoError(t, s.SyncDashboards(context.Background(), []DashboardSpec{spec}, nil))
			require.Equal(t, ActionCreated, resultFor(t, s, SectionDashboards).Action, "%+v", s.Results)

			body := createRequests(inv.f)[0]
			assert.Equal(t, "Copy", body["name"])
			assert.Contains(t, body, "c8y_Dashboard!type!gateway")
			dashboard := body["c8y_Dashboard"].(map[string]any)
			assert.Equal(t, "Copy", dashboard["name"])
			assert.Equal(t, "gateway", dashboard["deviceTypeValue"])
			assert.NotContains(t, dashboard, "author")
			raw, _ := json.Marshal(body)
			assert.NotContains(t, string(raw), "4711")
			assert.NotContains(t, string(raw), "serialNumber", "the device of another tenant is not written")
			if name == "dashboard.yaml" {
				assert.Contains(t, string(raw), "$HOME", "variables are not expanded in the file")
				assert.Contains(t, widgetsOf(t, body), "0123", "an unquoted key is kept as written")
			}
		})
	}
}

func TestSyncDashboardsFromFileFails(t *testing.T) {
	for name, tc := range map[string]struct {
		files    map[string]string
		path     string
		expected string
	}{
		"several files": {map[string]string{"d/a.json": "{}", "d/b.json": "{}"}, "d", "must select exactly one file, but it selects 2: a.json, b.json"},
		"empty":         {map[string]string{"a.json": "{}"}, "a.json", "the file has no dashboard"},
		"not an object": {map[string]string{"a.json": "[1]"}, "a.json", "cannot unmarshal array"},
		"uploaded file": {map[string]string{"a.json": `{"children": {"1": {"componentId": "Image", "config": {"imageBinaryId": "5"}}}}`}, "a.json", "dashboard.children.1: imageBinaryId is the ID of a file in one tenant (add the file of the widget to files of the entry)"},
	} {
		t.Run(name, func(t *testing.T) {
			inv := newFakeInventory(t)
			s := inv.syncer(t)
			for file, content := range tc.files {
				require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(s.Resolver.BaseDir, file)), 0o755))
				writeFile(t, s.Resolver.BaseDir, file, []byte(content))
			}
			require.NoError(t, s.SyncDashboards(context.Background(), []DashboardSpec{{Name: "a", DeviceType: "b", Source: &Source{Path: tc.path}}}, nil))
			result := resultFor(t, s, SectionDashboards)
			assert.Equal(t, ActionFailed, result.Action)
			assert.ErrorContains(t, result.Err, tc.expected)
			assert.Empty(t, createRequests(inv.f))
		})
	}
}

func TestValidateDashboards(t *testing.T) {
	for name, tc := range map[string]struct{ content, expected string }{
		"missing name":        {"dashboards: [{deviceType: a, dashboard: {icon: x}}]", "dashboards[0]: name is required"},
		"missing device type": {"dashboards: [{name: a, dashboard: {icon: x}}]", "dashboards[0]: deviceType is required"},
		"spaces":              {"dashboards: [{name: a, deviceType: 'b ', dashboard: {icon: x}}]", `dashboards[0]: deviceType "b " must not start or end with spaces`},
		"unknown state":       {"dashboards: [{name: a, deviceType: b, state: gone}]", `dashboards[0]: unknown state "gone": supported values are present, absent`},
		"no content":          {"dashboards: [{name: a, deviceType: b}]", "dashboards[0]: requires dashboard (the content) or source"},
		"both":                {"dashboards: [{name: a, deviceType: b, dashboard: {icon: x}, source: {path: x}}]", "dashboards[0]: dashboard and source are mutually exclusive"},
		"empty source":        {"dashboards: [{name: a, deviceType: b, source: {}}]", "dashboards[0]: source requires one of"},
		"empty application":   {"dashboards: [{name: a, deviceType: b, applications: [''], dashboard: {icon: x}}]", "dashboards[0].applications: an application key must not be empty"},
		"duplicate": {"dashboards: [{name: a, deviceType: b, state: absent}, {name: a, deviceType: c, state: absent}, {name: a, deviceType: b, state: absent}]",
			`dashboards[2]: duplicate dashboard "a" for the device type "b"`},
		"widget list":     {"dashboards: [{name: a, deviceType: b, dashboard: {children: []}}]", "dashboards[0].dashboard.children: must be an object with the widgets by their ID"},
		"widget":          {"dashboards: [{name: a, deviceType: b, dashboard: {children: {x: 1}}}]", "dashboards[0].dashboard.children.x: must be an object"},
		"duplicate key":   {"dashboards: [{name: a, deviceType: b, dashboard: {children: {1: {}, '1': {}}}}]", `mapping key "1" already defined`},
		"no file widget":  {"dashboards: [{name: a, deviceType: b, dashboard: {children: {}}, files: [{widget: Logo, source: {path: x}}]}]", `dashboards[0].files[0]: no widget has the title or key "Logo"`},
		"file twice":      {"dashboards: [{name: a, deviceType: b, dashboard: {children: {1: {title: Logo, componentId: Image}}}, files: [{widget: Logo, source: {path: x}}, {widget: '1', source: {path: x}}]}]", `dashboards[0].files[1]: widget "1" already has a file`},
		"title twice":     {"dashboards: [{name: a, deviceType: b, dashboard: {children: {1: {title: Logo}, 2: {title: Logo}}}, files: [{widget: Logo, source: {path: x}}]}]", `dashboards[0].files[0]: 2 widgets have the title "Logo": use the key of the widget (1, 2)`},
		"wrong widget":    {"dashboards: [{name: a, deviceType: b, dashboard: {children: {1: {componentId: Map}}}, files: [{widget: 1, source: {path: x}}]}]", `dashboards[0].files[0]: widget "1" can not have a file`},
		"file source":     {"dashboards: [{name: a, deviceType: b, source: {path: x}, files: [{widget: Logo, source: {}}]}]", "dashboards[0].files[0]: source requires one of"},
		"file widget":     {"dashboards: [{name: a, deviceType: b, source: {path: x}, files: [{source: {path: x}}]}]", "dashboards[0].files[0]: widget is required"},
		"empty role":      {"dashboards: [{name: a, deviceType: b, source: {path: x}, globalRoles: ['']}]", "dashboards[0].globalRoles: a name must not be empty"},
		"uploaded file":   {"dashboards: [{name: a, deviceType: b, dashboard: {children: {x: {config: {binaryId: '5'}}}}}]", "dashboards[0].dashboard.children.x: binaryId refers to a file or device of one tenant"},
		"global role IDs": {"dashboards: [{name: a, deviceType: b, dashboard: {globalRolesIds: [5]}}]", "dashboards[0].dashboard.globalRolesIds: the IDs of global roles differ between tenants (set globalRoles of the entry to their names)"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadManifest(writeManifest(t, tc.content))
			assert.ErrorContains(t, err, tc.expected)
		})
	}

	// An absent entry may keep its other fields
	manifest, err := LoadManifest(writeManifest(t, "dashboards: [{name: a, deviceType: b, state: absent, applications: [''], dashboard: {children: []}, source: {}}]"))
	require.NoError(t, err)
	assert.True(t, manifest.Dashboards[0].Absent())

	_, err = LoadManifest(writeManifest(t, "dashboards: [{name: a, deviceType: b, dashboard: {globalRolesIds: all, children: {x: {config: {imageBinaryId: null}}}}}]"))
	require.NoError(t, err)
}

func TestSchemaDashboards(t *testing.T) {
	schema := compileSchema(t)
	assert.NoError(t, validateYAML(t, schema, []byte("dashboards:\n  - {name: a, deviceType: b, applications: [x], dashboard: {children: {}}}\n  - {name: a, deviceType: c, source: {path: x.json}}\n  - {name: b, deviceType: b, state: absent}\n")))
	assert.Error(t, validateYAML(t, schema, []byte("dashboards:\n  - {name: a}\n")))
	assert.Error(t, validateYAML(t, schema, []byte("dashboards:\n  - {name: a, deviceType: b, state: gone}\n")))
	assert.Error(t, validateYAML(t, schema, []byte("dashboards:\n  - {name: a, deviceType: b, widgets: []}\n")))
}

func TestCheckManifestSourcesDashboards(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "good.json", []byte(`{"icon": "th"}`))
	writeFile(t, dir, "bad.json", []byte(`{"globalRolesIds": [1]}`))
	path := writeFile(t, dir, "tenant.yaml", []byte(`dashboards:
  - {name: good, deviceType: a, source: {path: good.json}}
  - {name: bad, deviceType: a, source: {path: bad.json}}
  - {name: missing, deviceType: a, source: {path: missing.json}}
  - {name: several, deviceType: a, source: {path: .}}
  - {name: absent, deviceType: a, state: absent, source: {path: missing.json}}
  - {name: file, deviceType: a, dashboard: {children: {1: {componentId: Image}}}, files: [{widget: 1, source: {path: good.json}}]}
  - {name: no file, deviceType: a, dashboard: {children: {1: {componentId: Image}}}, files: [{widget: 1, source: {path: missing.png}}]}
`))
	manifest, err := LoadManifest(path)
	require.NoError(t, err)
	result := &validateResult{}
	_, err = checkManifestSources(manifest, path, result)
	require.NoError(t, err)
	require.Len(t, result.Sources, 6)
	assert.Equal(t, sourceCheck{Path: "dashboards[0]", OK: true, Files: 1}, result.Sources[0])
	assert.Contains(t, result.Sources[1].Error, "globalRolesIds: the IDs of global roles differ")
	assert.NotEmpty(t, result.Sources[2].Error)
	assert.Contains(t, result.Sources[3].Error, "must select exactly one file")
	assert.Equal(t, sourceCheck{Path: "dashboards[5].files[0]", OK: true, Files: 1}, result.Sources[4])
	assert.NotEmpty(t, result.Sources[5].Error)
}

func TestIncludeDashboards(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o755))
	writeFile(t, dir, "sub/base.yaml", []byte(`dashboards:
  - {name: Overview, deviceType: a, source: {path: a.json}}
  - {name: Overview, deviceType: b, source: {path: b.json}}
  - {name: Files, deviceType: a, source: {path: a.json}, files: [{widget: Logo, source: {path: logo.png}}]}
`))
	main := writeFile(t, dir, "tenant.yaml", []byte(`include: [sub/base.yaml]
dashboards:
  - {name: Overview, deviceType: b, state: absent}
`))
	manifest, err := LoadManifest(main)
	require.NoError(t, err)
	require.Len(t, manifest.Dashboards, 3, "the name and device type identify a dashboard")
	assert.Equal(t, filepath.Join("sub", "a.json"), manifest.Dashboards[0].Source.Path)
	assert.True(t, manifest.Dashboards[1].Absent())
	assert.Equal(t, filepath.Join("sub", "logo.png"), manifest.Dashboards[2].Files[0].Source.Path)
}

// dashboardTenant is a simulated tenant with global roles, data point library
// entries and binaries
type dashboardTenant struct {
	*fakeInventory
	uploads int
	// deleted are the IDs of the deleted binaries
	deleted []string
}

// newDashboardTenant returns a tenant whose IDs all start with prefix
func newDashboardTenant(t *testing.T, prefix int, roles ...string) *dashboardTenant {
	tenant := &dashboardTenant{fakeInventory: newFakeInventory(t)}
	tenant.nextID = prefix * 1000
	var groups []map[string]any
	for i, name := range roles {
		groups = append(groups, map[string]any{"id": prefix*100 + i, "name": name})
	}
	tenant.f.JSON("GET /tenant/currentTenant", http.StatusOK, map[string]any{"name": "t123", "domainName": "t123.example.com"})
	tenant.f.JSON("GET /user/t123/groups", http.StatusOK, map[string]any{"groups": groups, "statistics": stats()})
	tenant.f.Handle("POST /inventory/binaries", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseMultipartForm(1<<20))
		object := map[string]any{}
		require.NoError(t, json.Unmarshal([]byte(r.FormValue("object")), &object))
		file, _, err := r.FormFile("file")
		require.NoError(t, err)
		content, err := io.ReadAll(file)
		require.NoError(t, err)
		tenant.uploads++
		id := fmt.Sprint(prefix*10000 + tenant.uploads)
		tenant.binary(id, fmt.Sprint(object["name"]), string(content), object)
		writeJSON(w, http.StatusCreated, map[string]any{"id": id})
	})
	return tenant
}

func (tenant *dashboardTenant) binary(id, name, content string, extra map[string]any) {
	object := map[string]any{"id": id, "name": name, "length": len(content), "c8y_IsBinary": ""}
	for key, value := range extra {
		object[key] = value
	}
	tenant.f.JSON("GET /inventory/managedObjects/"+id, http.StatusOK, object)
	tenant.f.Handle("GET /inventory/binaries/"+id, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(content))
	})
	tenant.f.Handle("DELETE /inventory/binaries/"+id, func(w http.ResponseWriter, r *http.Request) {
		tenant.deleted = append(tenant.deleted, id)
		w.WriteHeader(http.StatusNoContent)
	})
}

func (tenant *dashboardTenant) library(id, label, fragment, series string) {
	tenant.add(id, map[string]any{"c8y_Kpi": map[string]any{"label": label, "fragment": fragment, "series": series}})
}

// dashboard returns the only stored dashboard with the name
func (tenant *dashboardTenant) dashboard(t *testing.T, name string) (id string, object map[string]any) {
	t.Helper()
	for key, item := range tenant.objects {
		if item["name"] == name && item["c8y_Dashboard"] != nil {
			require.Nil(t, object)
			id, object = key, item
		}
	}
	require.NotNil(t, object)
	return id, object
}

func (tenant *dashboardTenant) export(t *testing.T, exporter *Exporter) (manifest []byte, notes string) {
	t.Helper()
	exporter.Client = tenant.f.Client()
	exporter.Sections = []string{SectionDashboards}
	_, notes = captureStdio(t, func() {
		exported, _, err := exporter.Export(context.Background())
		require.NoError(t, err)
		manifest, err = MarshalManifest(exported, "test")
		require.NoError(t, err)
	})
	return manifest, notes
}

func datapointOf(t *testing.T, object map[string]any, widget string) map[string]any {
	t.Helper()
	config := widgetsOf(t, object)[widget].(map[string]any)["config"].(map[string]any)
	return config["datapoints"].([]any)[0].(map[string]any)
}

func configOf(t *testing.T, object map[string]any, widget string) map[string]any {
	t.Helper()
	return widgetsOf(t, object)[widget].(map[string]any)["config"].(map[string]any)
}

// TestDashboardsBetweenTenants exports a dashboard which uses every kind of
// reference and applies it to a tenant with other IDs
func TestDashboardsBetweenTenants(t *testing.T) {
	source := newDashboardTenant(t, 5, "admins", "operators")
	source.library("99", "CPU load", "cpu", "load")
	source.binary("555", "logo.svg", "<svg/>", nil)
	stored := withWidget(typeDashboard("Overview", "thin-edge.io", map[string]any{"globalRolesIds": []any{float64(501)}}), "789", imageWidget())
	source.add("1", stored)

	dir := t.TempDir()
	content, notes := source.export(t, &Exporter{DashboardFiles: filepath.Join(dir, "dashboards"), ManifestDir: dir})
	text := string(content)
	assert.Contains(t, notes, "experimental")
	assert.NotContains(t, notes, "not exported")
	assert.Contains(t, text, "globalRoles:\n      - operators\n")
	assert.Contains(t, text, "__template: CPU load\n")
	assert.Contains(t, text, "files:\n      - widget: Logo\n        source:\n          path: dashboards/logo.svg\n")
	assert.Contains(t, text, "device: {}")
	for _, id := range []string{"501", "555", "4711", "\"99\"", "globalRolesIds", "imageBinaryId"} {
		assert.NotContains(t, text, id, "an ID of the source tenant")
	}
	assert.NoError(t, validateYAML(t, compileSchema(t), content))
	path := writeFile(t, dir, "tenant.yaml", content)
	manifest, err := LoadManifest(path)
	require.NoError(t, err)

	apply := func(tenant *dashboardTenant, dry bool) ChangeResult {
		s := tenant.syncer(t)
		s.Resolver = NewSourceResolver(dir, t.TempDir(), false)
		if s.DryRun = dry; dry {
			s.DryRunReader = tenant.f.Client()
		}
		require.NoError(t, s.SyncDashboards(context.Background(), manifest.Dashboards, nil))
		return resultFor(t, s, SectionDashboards)
	}
	result := apply(source, false)
	assert.Equal(t, ActionUnchanged, result.Action, "the source tenant does not change: %+v", result)
	assert.Zero(t, source.uploads)

	target := newDashboardTenant(t, 8, "operators", "admins")
	target.library("77", "CPU load", "cpu", "load")
	assert.Equal(t, ActionPlanned, apply(target, true).Action)
	assert.Zero(t, target.uploads, "a dry run uploads nothing")
	result = apply(target, false)
	require.Equal(t, ActionCreated, result.Action, "%+v", result)
	id, copied := target.dashboard(t, "Overview")
	assert.Equal(t, []any{float64(800)}, copied["c8y_Dashboard"].(map[string]any)["globalRolesIds"])
	assert.Equal(t, "77", datapointOf(t, copied, "0123")["__template"])
	assert.Equal(t, "80001", configOf(t, copied, "789")["imageBinaryId"])
	upload := string(target.f.Requests(http.MethodPost, "/inventory/binaries")[0].RawBody)
	assert.Contains(t, upload, "c8y_SHA256")
	assert.Contains(t, upload, "c8y_Global")
	assert.Contains(t, upload, "image/svg+xml", "a browser needs the type to show the image")
	assert.Len(t, target.f.Requests(http.MethodPost, "/inventory/managedObjects/"+id+"/childAdditions"), 1)

	assert.Equal(t, ActionUnchanged, apply(target, false).Action)
	assert.Equal(t, ActionUnchanged, apply(target, true).Action)
	assert.Equal(t, 1, target.uploads, "the same file is not uploaded again")

	// A new image is uploaded, and the entry of the library was recreated
	writeFile(t, dir, "dashboards/logo.svg", []byte("<svg id='2'/>"))
	delete(target.objects, "77")
	target.library("78", "CPU load", "cpu", "load")
	assert.Equal(t, "update widgets", apply(target, true).Detail)
	assert.Equal(t, "updated widgets", apply(target, false).Detail)
	_, copied = target.dashboard(t, "Overview")
	assert.Equal(t, "80002", configOf(t, copied, "789")["imageBinaryId"])
	assert.Equal(t, "78", datapointOf(t, copied, "0123")["__template"])
	assert.Empty(t, target.deleted, "an old version of the dashboard can use the old image")
}

func TestSyncDashboardsLibrary(t *testing.T) {
	tenant := newDashboardTenant(t, 5)
	datapoint := func(template any, fragment string) map[string]any {
		return map[string]any{"__template": template, "__target": map[string]any{}, "label": "Temp", "fragment": fragment, "series": "T"}
	}
	spec := func(points ...any) DashboardSpec {
		return DashboardSpec{Name: "Overview", DeviceType: "a", Dashboard: map[string]any{"children": map[string]any{
			"1": map[string]any{"componentId": "Data points graph", "config": map[string]any{"datapoints": points}},
		}}}
	}
	points := func() (templates []any) {
		_, object := tenant.dashboard(t, "Overview")
		for _, point := range configOf(t, object, "1")["datapoints"].([]any) {
			templates = append(templates, point.(map[string]any)["__template"])
		}
		return templates
	}
	original := spec(datapoint("Temp", "outside"), datapoint("Missing", "x"), datapoint(nil, "x"))

	// Without the entry the data point is complete, but not linked
	result := resultFor(t, syncDashboards(t, tenant.fakeInventory, original), SectionDashboards)
	assert.Equal(t, ActionCreated, result.Action)
	assert.Equal(t, "not linked, since the data point library has no entry: Missing, Temp", result.Detail)
	assert.Equal(t, []any{nil, nil, nil}, points())
	result = resultFor(t, syncDashboards(t, tenant.fakeInventory, original), SectionDashboards)
	assert.Equal(t, ActionUnchanged, result.Action, "%+v", result)

	// Labels are not unique: the measurement decides. The ID of a file which
	// the UI exported is of another tenant, so the label is used
	tenant.library("10", "Temp", "inside", "T")
	tenant.library("11", "Temp", "outside", "T")
	exported := spec(datapoint("Temp", "outside"), datapoint("424242", "inside"), datapoint(nil, "x"))
	assert.Equal(t, "updated widgets", resultFor(t, syncDashboards(t, tenant.fakeInventory, exported), SectionDashboards).Detail)
	assert.Equal(t, []any{"11", "10", nil}, points())
	assert.Equal(t, ActionUnchanged, resultFor(t, syncDashboards(t, tenant.fakeInventory, exported), SectionDashboards).Action)
}

func TestSyncDashboardsGlobalRoles(t *testing.T) {
	tenant := newDashboardTenant(t, 5, "a", "b")
	stored := typeDashboard("Overview", "x", map[string]any{"globalRolesIds": []any{float64(501), float64(500)}})
	tenant.add("1", stored)
	spec := DashboardSpec{Name: "Overview", DeviceType: "x", Dashboard: map[string]any{"globalRolesIds": []any{1, 2}}, GlobalRoles: []string{"a", "b"}}
	assert.Equal(t, ActionUnchanged, resultFor(t, syncDashboards(t, tenant.fakeInventory, spec), SectionDashboards).Action,
		"the names replace the IDs of an exported file, and the order does not matter")

	spec.GlobalRoles = []string{"b"}
	assert.Equal(t, "updated globalRolesIds", resultFor(t, syncDashboards(t, tenant.fakeInventory, spec), SectionDashboards).Detail)

	spec.GlobalRoles = []string{"b", "new"}
	result := resultFor(t, syncDashboards(t, tenant.fakeInventory, spec), SectionDashboards)
	assert.ErrorContains(t, result.Err, `global role "new": not found`)

	// A dry run knows the roles which the globalRoles section would create
	s := tenant.syncer(t)
	s.DryRun, s.DryRunReader = true, tenant.f.Client()
	require.NoError(t, s.SyncDashboards(context.Background(), []DashboardSpec{spec}, []GlobalRoleSpec{{Name: "new"}}))
	assert.Equal(t, "update globalRolesIds", resultFor(t, s, SectionDashboards).Detail)

	for name, sections := range map[string][]string{"apply": SectionOrder, "export": ExportSections} {
		assert.Less(t, slices.Index(sections, SectionGlobalRoles), slices.Index(sections, SectionDashboards), name)
	}
}

func TestSyncDashboardsFileFailures(t *testing.T) {
	setup := func(t *testing.T) (*dashboardTenant, *Syncer, DashboardSpec) {
		tenant := newDashboardTenant(t, 5)
		s := tenant.syncer(t)
		writeFile(t, s.Resolver.BaseDir, "a.png", []byte("a"))
		return tenant, s, DashboardSpec{Name: "Overview", DeviceType: "x",
			Dashboard: map[string]any{"children": map[string]any{"1": map[string]any{"componentId": "Image"}, "2": map[string]any{"componentId": "markdown"}}},
			Files:     []DashboardFileSpec{{Widget: "1", Source: Source{Path: "a.png"}}, {Widget: "2", Source: Source{Path: "a.png"}}}}
	}
	t.Run("create", func(t *testing.T) {
		tenant, s, spec := setup(t)
		tenant.f.JSON("POST /inventory/managedObjects", http.StatusForbidden, map[string]any{"error": "security/Forbidden"})
		require.NoError(t, s.SyncDashboards(context.Background(), []DashboardSpec{spec}, nil))
		assert.Equal(t, ActionFailed, resultFor(t, s, SectionDashboards).Action)
		assert.Equal(t, []string{"50001", "50002"}, tenant.deleted, "the uploaded files are not left behind")
	})
	t.Run("missing file", func(t *testing.T) {
		tenant, s, spec := setup(t)
		spec.Files[1].Source.Path = "missing.md"
		require.NoError(t, s.SyncDashboards(context.Background(), []DashboardSpec{spec}, nil))
		assert.Equal(t, ActionFailed, resultFor(t, s, SectionDashboards).Action)
		assert.Zero(t, tenant.uploads)
		assert.Empty(t, createRequests(tenant.f))
	})
	t.Run("not downloaded", func(t *testing.T) {
		tenant, s, spec := setup(t)
		spec.Files[1].Source = Source{URL: "https://example.com/a.md"}
		s.DryRun, s.DryRunReader = true, tenant.f.Client()
		require.NoError(t, s.SyncDashboards(context.Background(), []DashboardSpec{spec}, nil))
		assert.Equal(t, "create; files are not downloaded in dry-run", resultFor(t, s, SectionDashboards).Detail)
	})
}

func TestExportDashboardFiles(t *testing.T) {
	tenant := newDashboardTenant(t, 5)
	tenant.binary("1000", "../../logo.png", "one", nil)
	tenant.binary("1001", "logo.png", "two", nil)
	tenant.binary("1002", "copy/logo.png", "one", nil)
	widget := func(title, id string) map[string]any {
		return map[string]any{"componentId": "Image", "title": title, "config": map[string]any{"imageBinaryId": id}}
	}
	stored := typeDashboard("Files", "a", nil)
	stored["c8y_Dashboard"].(map[string]any)["children"] = map[string]any{
		"1": widget("Logo", "1000"), "2": widget("Logo", "1001"), "3": widget("Other", "1002"), "4": widget("Gone", "1003"),
	}
	tenant.add("1", stored)

	dir := t.TempDir()
	files := filepath.Join(dir, "files")
	content, notes := tenant.export(t, &Exporter{DashboardFiles: files, ManifestDir: filepath.Join(dir, "manifests")})
	manifest, err := LoadManifest(writeManifest(t, string(content)))
	require.NoError(t, err)
	assert.Equal(t, []DashboardFileSpec{
		{Widget: "1", Source: Source{Path: "../files/logo.png"}},
		{Widget: "2", Source: Source{Path: "../files/logo-2.png"}},
		{Widget: "Other", Source: Source{Path: "../files/logo.png"}},
	}, manifest.Dashboards[0].Files)
	assert.Contains(t, notes, "the uploaded file of the widget no longer exists): Files [a]: Gone")
	written, err := os.ReadFile(filepath.Join(files, "logo-2.png"))
	require.NoError(t, err)
	assert.Equal(t, "two", string(written))
	_, err = os.Stat(filepath.Join(dir, "logo.png"))
	assert.ErrorIs(t, err, os.ErrNotExist, "a name can not leave the directory")

	// An existing file with another content is only overwritten with --force
	writeFile(t, files, "logo.png", []byte("mine"))
	exporter := &Exporter{Client: tenant.f.Client(), DashboardFiles: files}
	captureStdio(t, func() { _, err = exporter.dashboards(context.Background()) })
	assert.ErrorContains(t, err, "logo.png already exists with another content (use --force to overwrite)")
	exporter.Force = true
	captureStdio(t, func() { _, err = exporter.dashboards(context.Background()) })
	assert.NoError(t, err)

	_, notes = tenant.export(t, &Exporter{})
	assert.Contains(t, notes, "4 not exported (the widget shows an uploaded file; use --dashboard-files to export it)")
}

func TestExportDashboardsRoundTrip(t *testing.T) {
	inv := newDashboardTenant(t, 5, "operators")
	inv.add("1", withWidget(typeDashboard("Overview", "thin-edge.io", nil), "789", imageWidget()))
	inv.add("2", typeDashboard("Legacy", "a", map[string]any{"columns": nil, "globalRolesIds": "all"}))
	everywhere := withWidget(typeDashboard("Everywhere", "a", nil), "5", map[string]any{
		"id": "5", "componentId": "custom", "title": "Custom",
		"config": map[string]any{"asset": map[string]any{"id": "31337"}, "groupIds": []any{"1", "2"}, "widgetId": "abc", "_id": 5},
	})
	delete(everywhere, "c8y_AppliedToApplications")
	inv.add("3", everywhere)
	// Left out
	hidden := typeDashboard("Hidden", "a", nil)
	hidden["c8y_AppliedToApplications"] = []any{}
	inv.add("4", hidden)
	inv.add("5", typeDashboard("Managers", "a", map[string]any{"globalRolesIds": []any{float64(500), float64(12)}}))
	inv.add("6", typeDashboard("Twice", "a", nil))
	inv.add("7", typeDashboard("Twice", "a", nil))
	device := typeDashboard("Device dashboard", "a", nil)
	delete(device, "c8y_Dashboard!type!a")
	device["c8y_Dashboard!device!4711"] = map[string]any{}
	inv.add("8", device)
	inv.add("9", withWidget(typeDashboard("Old", "b", nil), "9", map[string]any{
		"name": "SCADA", "title": "Plant", "config": map[string]any{"binaryId": "1", "deviceIds": map[string]any{"x": "2"}},
	}))

	raw, notes := inv.export(t, &Exporter{})
	text := string(raw)
	assert.Contains(t, notes, "use --dashboard-files to export it): Overview [thin-edge.io]: Logo")
	assert.Contains(t, notes, "limited to a global role which no longer exists): Managers [a]")
	assert.Contains(t, notes, "hidden in every application, which a manifest can't declare): Hidden [a]")
	assert.Contains(t, notes, "Twice [a] (id 6), Twice [a] (id 7)")
	assert.Contains(t, notes, "the widget refers to a file or devices of this tenant): Old [b]: Plant")
	assert.Contains(t, notes, "look like IDs of this tenant: Everywhere [a]: Custom (asset.id), Everywhere [a]: Custom (groupIds)")
	assert.NotContains(t, notes, "Device dashboard")

	assert.NotContains(t, text, "4711", "no device of the tenant")
	assert.NotContains(t, text, "secret-device")
	assert.NotContains(t, text, "someone@example.com")
	assert.NotContains(t, text, "deviceTypeValue")
	assert.NotContains(t, text, "__template", "a link to an entry which no longer exists")
	assert.Contains(t, text, "empty: []", "empty values of a widget are kept")
	assert.NoError(t, validateYAML(t, compileSchema(t), raw))

	// Applying the written manifest to the same tenant changes nothing
	manifest, err := LoadManifest(writeManifest(t, text))
	require.NoError(t, err)
	names := []string{}
	for _, spec := range manifest.Dashboards {
		names = append(names, spec.Label())
	}
	assert.Equal(t, []string{"Everywhere [a]", "Legacy [a]", "Old [b]", "Overview [thin-edge.io]"}, names)
	for _, result := range syncDashboards(t, inv.fakeInventory, manifest.Dashboards...).Results {
		assert.Equal(t, ActionUnchanged, result.Action, "%+v", result)
	}

	// Applying it to an empty tenant and exporting that gives the same
	other := newDashboardTenant(t, 8)
	for _, result := range syncDashboards(t, other.fakeInventory, manifest.Dashboards...).Results {
		assert.Equal(t, ActionCreated, result.Action, "%+v", result)
	}
	copied, _ := other.export(t, &Exporter{})
	assert.Equal(t, text, string(copied))
}

func TestExportDashboardsIsOptIn(t *testing.T) {
	assert.NotContains(t, defaultExportSections(), SectionDashboards)
	assert.False(t, (&Exporter{}).enabled(SectionDashboards))
	assert.True(t, (&Exporter{Sections: []string{"dashboards"}}).enabled(SectionDashboards))
}
