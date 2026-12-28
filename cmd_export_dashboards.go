package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/inventory/managedobjects"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/model"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
)

// Reasons why a dashboard or one of its widgets is not exported
const (
	omitDashboardDuplicate   = "several dashboards with the same name and device type"
	omitDashboardRoles       = "limited to a global role which no longer exists"
	omitDashboardHidden      = "hidden in every application, which a manifest can't declare"
	omitDashboardFile        = "the widget shows an uploaded file; use --dashboard-files to export it"
	omitDashboardFileMissing = "the uploaded file of the widget no longer exists"
	omitDashboardWidget      = "the widget refers to a file or devices of this tenant"
)

// dashboards exports the device type dashboards, sorted by device type and
// name. What the manifest can't declare is left out with a note.
func (e *Exporter) dashboards(ctx context.Context) ([]DashboardSpec, error) {
	exportNote(SectionDashboards, dashboardsExperimentalNote)
	opts := managedobjects.ListOptions{
		Query:             model.NewInventoryQuery().HasFragment(dashboardFragment).AddOrderBy("creationTime").Build(),
		PaginationOptions: pagination.PaginationOptions{PageSize: dashboardPageSize},
	}
	seen := map[string]bool{}
	count := map[string]int{}
	var items []jsonmodels.ManagedObject
	for item, err := range e.Client.ManagedObjects.ListAll(ctx, opts).Items() {
		if err != nil {
			return nil, err
		}
		deviceType := dashboardDeviceType(item)
		if seen[item.ID()] || !isTypeDashboard(item, deviceType) {
			continue
		}
		seen[item.ID()] = true
		count[dashboardLabel(item.Name(), deviceType)]++
		items = append(items, item)
	}

	exporter := &dashboardExporter{Exporter: e, omitted: newOmittedItems(SectionDashboards), files: map[string][]byte{}}
	var specs []DashboardSpec
	for _, item := range items {
		if label := dashboardLabel(item.Name(), dashboardDeviceType(item)); count[label] > 1 {
			exporter.omitted.add(omitDashboardDuplicate, fmt.Sprintf("%s (id %s)", label, item.ID()))
			continue
		}
		spec, ok, err := exporter.export(ctx, item)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dashboardLabel(item.Name(), dashboardDeviceType(item)), err)
		}
		if ok {
			specs = append(specs, spec)
		}
	}
	exporter.omitted.note()
	if len(exporter.ids) > 0 {
		names := strings.Join(exporter.ids[:min(len(exporter.ids), maxOmittedNames)], ", ")
		if more := len(exporter.ids) - maxOmittedNames; more > 0 {
			names += fmt.Sprintf(" and %d more", more)
		}
		exportNote(SectionDashboards, "check before you apply it to another tenant, these values look like IDs of this tenant: "+names)
	}
	slices.SortStableFunc(specs, func(a, b DashboardSpec) int {
		return cmp.Or(cmp.Compare(a.DeviceType, b.DeviceType), cmp.Compare(a.Name, b.Name))
	})
	return specs, nil
}

func dashboardDeviceType(item jsonmodels.ManagedObject) string {
	return item.Get(dashboardFragment + ".deviceTypeValue").String()
}

// dashboardExporter exports dashboards without the IDs of the tenant
type dashboardExporter struct {
	*Exporter
	omitted *omittedItems
	// ids are the values in widgets which look like an ID
	ids []string

	// roles are the names of the global roles by ID and library the entries
	// of the data point library, both read when first needed
	roles       map[string]string
	library     []libraryEntry
	libraryRead bool
	// files are the exported files by name
	files map[string][]byte
}

// export returns the manifest entry of a dashboard. ok is false when it can't
// be declared (added to omitted).
func (e *dashboardExporter) export(ctx context.Context, item jsonmodels.ManagedObject) (spec DashboardSpec, ok bool, err error) {
	spec = DashboardSpec{
		Name:         item.Name(),
		DeviceType:   dashboardDeviceType(item),
		Applications: dashboardApplications(item),
		Dashboard:    DashboardContent{},
	}
	label := spec.Label()
	if applications := item.Get(dashboardApplicationsFragment); applications.IsArray() && len(spec.Applications) == 0 {
		e.omitted.add(omitDashboardHidden, label)
		return spec, false, nil
	}

	content, _ := item.Get(dashboardFragment).Value().(map[string]any)
	content, _ = integralNumbers(content).(map[string]any)
	if roles, isList := content[dashboardGlobalRoles].([]any); isList {
		delete(content, dashboardGlobalRoles)
		if spec.GlobalRoles, err = e.roleNames(ctx, roles); err != nil {
			return spec, false, err
		}
		if len(spec.GlobalRoles) < len(roles) {
			// Without the role, other users would see the dashboard
			e.omitted.add(omitDashboardRoles, label)
			return spec, false, nil
		}
	}
	for key, value := range content {
		if !slices.Contains(dashboardBookkeeping, key) && !slices.Contains(dashboardEntrySettings, key) {
			spec.Dashboard[key] = value
		}
	}
	if widgets, isObject := dashboardWidgets(content, noDashboardDevice); isObject {
		spec.Dashboard[dashboardChildren] = widgets
		if err := e.libraryNames(ctx, widgets); err != nil {
			return spec, false, err
		}
		for _, id := range sortedKeys(widgets) {
			widget, isObject := widgets[id].(map[string]any)
			if !isObject {
				continue // refused by the validation below
			}
			name := label + ": " + widgetName(widget, id)
			reason, err := e.widgetFile(ctx, &spec, id, widget)
			if err != nil {
				return spec, false, err
			}
			if reason == "" && dashboardTenantReference(widget) != "" {
				reason = omitDashboardWidget
			}
			if reason != "" {
				e.omitted.add(reason, name)
				delete(widgets, id)
				continue
			}
			for _, path := range idPaths("", widget["config"]) {
				e.ids = append(e.ids, fmt.Sprintf("%s (%s)", name, path))
			}
		}
	}
	if omitInvalid(validateDashboard("", spec), label, e.omitted) {
		return spec, false, nil
	}
	return spec, true, nil
}

// roleNames returns the names of the global roles which exist, sorted
func (e *dashboardExporter) roleNames(ctx context.Context, ids []any) (names []string, err error) {
	if e.roles == nil && len(ids) > 0 {
		if e.roles, err = globalRoleNames(ctx, e.Client); err != nil {
			return nil, err
		}
	}
	for _, id := range ids {
		if name := e.roles[fmt.Sprint(id)]; name != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// libraryNames replaces the IDs of data point library entries in widgets with
// the label of the entry. A link to an entry which no longer exists is
// removed.
func (e *dashboardExporter) libraryNames(ctx context.Context, widgets map[string]any) (err error) {
	links := libraryLinks(widgets)
	if len(links) == 0 {
		return nil
	}
	if !e.libraryRead {
		if e.library, err = listLibrary(ctx, e.Client); err != nil {
			return err
		}
		e.libraryRead = true
	}
	for _, datapoint := range links {
		id := fmt.Sprint(datapoint[dashboardTemplate])
		delete(datapoint, dashboardTemplate)
		for _, entry := range e.library {
			if entry.id == id && entry.label != "" {
				datapoint[dashboardTemplate] = entry.label
			}
		}
	}
	return nil
}

// widgetFile writes the uploaded file of a widget to the directory for
// dashboard files, and refers to it in the entry instead of the ID. It
// returns the reason when that is not possible.
func (e *dashboardExporter) widgetFile(ctx context.Context, spec *DashboardSpec, id string, widget map[string]any) (reason string, err error) {
	key := widgetFileKey(widget)
	config, _ := widget["config"].(map[string]any)
	if key == "" || isEmptyValue(config[key]) {
		return "", nil
	}
	if e.DashboardFiles == "" {
		return omitDashboardFile, nil
	}
	var filename string
	stored, err := openTenantBinary(ctx, e.Client, fmt.Sprint(config[key]), func(binary binaryInfo) bool {
		filename = binary.Name
		return true
	})
	if errors.Is(err, errBinaryMissing) {
		return omitDashboardFileMissing, nil
	}
	if err != nil {
		return "", err
	}
	defer stored.Close()
	content, err := io.ReadAll(stored)
	if err != nil {
		return "", fmt.Errorf("download the uploaded file: %w", err)
	}
	path, err := e.writeFile(filename, content)
	if err != nil {
		return "", err
	}
	delete(config, key)
	spec.Files = append(spec.Files, DashboardFileSpec{Widget: fileWidgetName(*spec, id), Source: Source{Path: path}})
	return "", nil
}

// writeFile writes an uploaded file and returns its path relative to the
// manifest. Files with the same name and another content get a number.
func (e *dashboardExporter) writeFile(filename string, content []byte) (string, error) {
	// The name comes from the tenant: keep it inside the directory
	filename = filepath.Base(strings.ReplaceAll(filename, `\`, "/"))
	if strings.Trim(filename, "./") == "" {
		filename = "file"
	}
	extension := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, extension)
	for i := 2; ; i++ {
		written, exists := e.files[filename]
		if !exists {
			break
		}
		if bytes.Equal(written, content) {
			return e.manifestPath(filename)
		}
		filename = fmt.Sprintf("%s-%d%s", base, i, extension)
	}

	path := filepath.Join(e.DashboardFiles, filename)
	existing, err := os.ReadFile(path)
	switch {
	case err == nil && !bytes.Equal(existing, content) && !e.Force:
		return "", fmt.Errorf("%s already exists with another content (use --force to overwrite)", path)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return "", err
	}
	if err := os.MkdirAll(e.DashboardFiles, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		return "", err
	}
	e.files[filename] = content
	return e.manifestPath(filename)
}

// manifestPath returns the path of a written file relative to the manifest
func (e *dashboardExporter) manifestPath(filename string) (string, error) {
	directory, err := filepath.Abs(e.DashboardFiles)
	if err != nil {
		return "", err
	}
	manifest, err := filepath.Abs(e.ManifestDir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(directory, filename)
	if relative, err := filepath.Rel(manifest, path); err == nil {
		path = relative
	}
	return filepath.ToSlash(path), nil
}

// fileWidgetName returns the title of a widget when it finds the widget, and
// its key otherwise
func fileWidgetName(spec DashboardSpec, id string) string {
	children, _ := spec.Dashboard[dashboardChildren].(map[string]any)
	widget, _ := children[id].(map[string]any)
	if title, _ := widget["title"].(string); strings.TrimSpace(title) != "" {
		if found, _, err := findFileWidget(spec.Dashboard, title); err == nil && found == id {
			return title
		}
	}
	return id
}

// widgetName names a widget by its title, or by its key
func widgetName(widget map[string]any, id string) string {
	title, _ := widget["title"].(string)
	return cmp.Or(title, id)
}

// idPaths returns the paths of the values in a widget configuration which
// look like the ID of a managed object: a number with a key such as id,
// assetId or deviceIds
func idPaths(path string, value any) []string {
	var paths []string
	switch v := value.(type) {
	case map[string]any:
		for _, key := range sortedKeys(v) {
			if slices.Contains(dashboardDeviceKeys, key) {
				continue
			}
			child := strings.TrimPrefix(path+"."+key, ".")
			isID := key == "id" || strings.HasSuffix(key, "Id") || strings.HasSuffix(key, "Ids") || strings.HasSuffix(key, "ID")
			values, isList := v[key].([]any)
			if !isList {
				values = []any{v[key]}
			}
			if isID && slices.ContainsFunc(values, func(item any) bool { return isNumericID(fmt.Sprint(item)) }) {
				paths = append(paths, child)
				continue
			}
			paths = append(paths, idPaths(child, v[key])...)
		}
	case []any:
		for i, item := range v {
			paths = append(paths, idPaths(fmt.Sprintf("%s[%d]", path, i), item)...)
		}
	}
	return paths
}
