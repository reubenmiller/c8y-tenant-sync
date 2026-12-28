package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/core"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/inventory/managedobjects"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/model"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/usergroups"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
	"github.com/tidwall/gjson"
	"gopkg.in/yaml.v3"
)

// dashboardsExperimentalNote is shown where the section is used. There is no
// public interface for dashboards: the section reads and writes the format the
// UI uses internally.
const dashboardsExperimentalNote = "experimental: dashboards are stored in an internal format of the UI, which can change without notice"

// Device type dashboards as the Cumulocity UI stores them: one managed
// object with the settings and widgets in c8y_Dashboard and a marker
// fragment naming the device type (c8y_Dashboard!type!<device type>). The UI
// shows it on every device of the type.
const (
	dashboardFragment             = "c8y_Dashboard"
	dashboardTypeMarkerPrefix     = "c8y_Dashboard!type!"
	dashboardApplicationsFragment = "c8y_AppliedToApplications"
	dashboardGlobalFragment       = "c8y_Global"
	// dashboardHistoryFragment holds the versions of the dashboard, the
	// current one first. The UI can restore all but the first.
	dashboardHistoryFragment = "c8y_DashboardHistory"
	dashboardHistoryLimit    = 10

	// Settings in c8y_Dashboard which need special treatment
	dashboardChildren    = "children"
	dashboardColumns     = "columns"
	dashboardGlobalRoles = "globalRolesIds"

	// The icon and priority the UI gives a new dashboard
	dashboardDefaultIcon     = "th"
	dashboardDefaultPriority = 5000
)

// dashboardPageSize is the page size to list dashboards with. Dashboards are
// large, since the UI stores up to 10 old versions in each.
const dashboardPageSize = 100

// dashboardEntrySettings are the settings of c8y_Dashboard which are set from
// the fields of the manifest entry
var dashboardEntrySettings = []string{"name", "deviceType", "deviceTypeValue"}

// dashboardBookkeeping are the settings of c8y_Dashboard the UI maintains
// itself: the last change and the time context a user saved
var dashboardBookkeeping = []string{"created", "author", "historyDescription", "dashboardState"}

// dashboardDeviceKeys are the keys in a widget configuration which hold a
// device. The UI replaces them with the viewed device on type dashboards.
var dashboardDeviceKeys = []string{"device", "__target"}

// dashboardFileKeys are the keys in the configuration of a widget which hold
// the ID of its uploaded file, by the component of the widget in lower case
var dashboardFileKeys = map[string]string{
	"image":    "imageBinaryId",
	"markdown": "markdownBinaryId",
}

// dashboardTemplate is the key of a data point in a widget which links it to
// its entry in the data point library
const dashboardTemplate = "__template"

// dashboardTenantKeys are the keys in a widget configuration which refer to
// uploaded files or devices of one tenant (the image, markdown and legacy
// SCADA widgets)
var dashboardTenantKeys = []string{"imageBinaryId", "markdownBinaryId", "binaryId", "deviceIds"}

// dashboardDefaultPatterns select the dashboard file in a directory
var dashboardDefaultPatterns = []string{"*.json", "*.yaml", "*.yml"}

// resolvedDashboardSource returns the source with the default patterns
// applied
func resolvedDashboardSource(source Source) Source {
	if source.Path != "" && len(source.Patterns) == 0 {
		source.Patterns = dashboardDefaultPatterns
	}
	return source
}

// dashboardLabel names a dashboard in results and messages
func dashboardLabel(name, deviceType string) string {
	return fmt.Sprintf("%s [%s]", name, deviceType)
}

// SyncDashboards ensures the device type dashboards exist with their
// settings, widgets and applications, or (state absent) that they do not
// exist. A dashboard is identified by its name and device type; dashboards
// which are not listed are never changed. The manifest has no IDs of the
// tenant: global roles, data point library entries and files are looked up.
//
// A dry run compares with the tenant when it can read it, and otherwise
// lists the planned changes. The global roles of the manifest which the
// tenant does not have yet count as existing in a dry run.
func (s *Syncer) SyncDashboards(ctx context.Context, specs []DashboardSpec, globalRoles []GlobalRoleSpec) error {
	lookup := &dashboardLookup{}
	if s.DryRun {
		for _, role := range globalRoles {
			if !role.Absent() {
				lookup.plannedRoles = append(lookup.plannedRoles, role.Name)
			}
		}
	}
	for _, spec := range specs {
		if spec.Absent() {
			s.deleteDashboard(ctx, spec)
			continue
		}
		s.ensureDashboard(ctx, spec, lookup)
	}
	return nil
}

// ensureDashboard finds, creates or updates a single dashboard and records
// the result
func (s *Syncer) ensureDashboard(ctx context.Context, spec DashboardSpec, lookup *dashboardLookup) {
	label := spec.Label()
	desired, files, ok := s.dashboardContent(spec)
	if !ok {
		return
	}

	reader := s.readClient()
	if reader == nil {
		// A dry run which cannot read the tenant
		s.record(SectionDashboards, label, ActionPlanned, "ensure dashboard", nil)
		return
	}
	existing, err := findDashboard(ctx, reader, spec.Name, spec.DeviceType)
	if err != nil {
		s.record(SectionDashboards, label, ActionFailed, "find dashboard", err)
		return
	}
	var current map[string]any
	if existing != nil {
		current, _ = existing.Get(dashboardFragment).Value().(map[string]any)
	}

	if len(spec.GlobalRoles) > 0 {
		ids, err := lookup.roleIDs(ctx, reader, spec.GlobalRoles)
		if err != nil {
			s.record(SectionDashboards, label, ActionFailed, "find global roles", err)
			return
		}
		desired[dashboardGlobalRoles] = ids
	}
	notes, err := lookup.linkLibrary(ctx, reader, desired, current)
	if err != nil {
		s.record(SectionDashboards, label, ActionFailed, "find data point library entries", err)
		return
	}
	uploads, err := s.reuseDashboardFiles(ctx, reader, files, desired, current)
	if err != nil {
		s.record(SectionDashboards, label, ActionFailed, "compare files", err)
		return
	}
	for _, file := range uploads {
		if file.path == "" {
			notes = append(notes, "files are not downloaded in dry-run")
			break
		}
	}
	record := func(action Action, detail string) {
		parts := append([]string{detail}, notes...)
		parts = slices.DeleteFunc(parts, func(part string) bool { return part == "" })
		s.record(SectionDashboards, label, action, strings.Join(parts, "; "), nil)
	}

	if s.DryRun {
		detail := "create"
		if existing != nil {
			_, names := dashboardDiff(spec, desired, *existing, current)
			if len(names) == 0 {
				record(ActionUnchanged, "")
				return
			}
			detail = "update " + strings.Join(names, ", ")
		}
		record(ActionPlanned, detail)
		return
	}

	uploaded, err := s.uploadDashboardFiles(ctx, uploads, desired)
	if err != nil {
		s.record(SectionDashboards, label, ActionFailed, "upload file", err)
		return
	}
	fail := func(detail string, err error) {
		// Nothing refers to the new files
		for _, id := range uploaded {
			if result := s.Client.Binaries.Delete(ctx, id); result.Err != nil {
				err = fmt.Errorf("%w; the uploaded file %s could not be deleted: %w", err, id, result.Err)
			}
		}
		s.record(SectionDashboards, label, ActionFailed, detail, err)
	}

	action, detail := ActionCreated, ""
	var dashboardID string
	if existing == nil {
		created := s.Client.ManagedObjects.Create(ctx, dashboardBody(spec, desired))
		if created.Err != nil {
			fail("create dashboard", created.Err)
			return
		}
		dashboardID = created.Data.ID()
	} else {
		body, names := dashboardDiff(spec, desired, *existing, current)
		if len(names) == 0 {
			record(ActionUnchanged, "")
			return
		}
		dashboardID = existing.ID()
		body[SyncToolFragment] = syncMeta()
		result := s.Client.ManagedObjects.Update(ctx, dashboardID, body)
		if result.Err != nil {
			fail("update dashboard", result.Err)
			return
		}
		action, detail = ActionUpdated, "updated "+strings.Join(names, ", ")
	}
	// The UI keeps the file of a widget as a child of the dashboard as well
	for _, id := range uploaded {
		if result := s.Client.ManagedObjects.ChildAdditions.Assign(ctx, dashboardID, id); result.Err != nil {
			s.record(SectionDashboards, label, ActionFailed, "assign the uploaded file to the dashboard", result.Err)
			return
		}
	}
	record(action, detail)
}

// deleteDashboard deletes a dashboard with state absent if it exists
func (s *Syncer) deleteDashboard(ctx context.Context, spec DashboardSpec) {
	label := spec.Label()
	reader := s.readClient()
	if reader == nil {
		s.record(SectionDashboards, label, ActionPlanned, "delete if it exists", nil)
		return
	}
	existing, err := findDashboard(ctx, reader, spec.Name, spec.DeviceType)
	if err != nil {
		s.record(SectionDashboards, label, ActionFailed, "find dashboard", err)
		return
	}
	if existing == nil {
		s.record(SectionDashboards, label, ActionUnchanged, "absent", nil)
		return
	}
	if s.DryRun {
		s.record(SectionDashboards, label, ActionPlanned, "delete", nil)
		return
	}
	result := s.Client.ManagedObjects.Delete(ctx, existing.ID(), managedobjects.DeleteOptions{})
	if result.Err != nil {
		s.record(SectionDashboards, label, ActionFailed, "delete dashboard", result.Err)
		return
	}
	s.record(SectionDashboards, label, ActionDeleted, "", nil)
}

// dashboardContent returns the c8y_Dashboard settings to write for an entry,
// read from its source if it has one, and the files of its widgets. ok is
// false when the outcome has been recorded already (a failure, or a file a
// dry run does not download).
func (s *Syncer) dashboardContent(spec DashboardSpec) (desired map[string]any, files []dashboardFile, ok bool) {
	label := spec.Label()
	// oneFile returns the single file of a source ("" for a remote file in a
	// dry run, which does not download it)
	oneFile := func(source Source) (path, filename string, ok bool) {
		resolved, ok := s.resolveSource(SectionDashboards, label, source)
		if !ok {
			return "", "", false
		}
		if err := checkDashboardFiles(resolved); err != nil {
			s.record(SectionDashboards, label, ActionFailed, "resolve source", err)
			return "", "", false
		}
		if resolved, ok = s.fetchFiles(SectionDashboards, resolved); !ok {
			return "", "", false
		}
		if s.notDownloaded(resolved[0]) {
			return "", resolved[0].Filename, true
		}
		return resolved[0].Path, resolved[0].Filename, true
	}

	var content map[string]any
	var err error
	if spec.Source == nil {
		var errs []string
		content, files, errs = declaredDashboard(spec, spec.Dashboard)
		if len(errs) > 0 { // already checked when the manifest was loaded
			err = errors.New(strings.Join(errs, "; "))
		}
	} else {
		path, filename, ok := oneFile(resolvedDashboardSource(*spec.Source))
		if !ok {
			return nil, nil, false
		}
		if path == "" {
			s.record(SectionDashboards, label, ActionPlanned, "ensure dashboard from "+filename+" (not downloaded in dry-run)", nil)
			return nil, nil, false
		}
		content, files, err = loadDashboardFile(spec, path)
	}
	if err != nil {
		s.record(SectionDashboards, label, ActionFailed, "read dashboard", err)
		return nil, nil, false
	}
	for i := range files {
		if files[i].path, files[i].filename, ok = oneFile(files[i].source); !ok {
			return nil, nil, false
		}
	}
	return desiredDashboard(spec, content), files, true
}

// dashboardFile is the declared file of a widget
type dashboardFile struct {
	// widget is the key of the widget and property the key in its
	// configuration which holds the ID of the file
	widget, property string
	source           Source
	// path of the local file ("": not downloaded in a dry run)
	path, filename string
}

// declaredDashboard returns the declared content without the IDs which the
// files and globalRoles of the entry replace, and the files by widget. The
// messages in errs start with the path of the setting in the entry.
func declaredDashboard(spec DashboardSpec, declared map[string]any) (content map[string]any, files []dashboardFile, errs []string) {
	content = cloneMap(declared)
	if len(spec.GlobalRoles) > 0 {
		delete(content, dashboardGlobalRoles)
	}
	seen := map[string]bool{}
	for i, file := range spec.Files {
		id, property, err := findFileWidget(content, file.Widget)
		if err == nil && seen[id] {
			err = fmt.Errorf("widget %q already has a file", file.Widget)
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("files[%d]: %v", i, err))
			continue
		}
		seen[id] = true
		setWidgetConfig(content, id, property, nil)
		files = append(files, dashboardFile{widget: id, property: property, source: file.Source})
	}
	for _, err := range validateDashboardContent(content) {
		errs = append(errs, "dashboard."+err)
	}
	return content, files, errs
}

// findFileWidget finds a widget by its key or title, and the key in its
// configuration which holds the ID of its file
func findFileWidget(content map[string]any, name string) (id, property string, err error) {
	children, _ := content[dashboardChildren].(map[string]any)
	if _, ok := children[name]; ok {
		id = name
	} else {
		var matches []string
		for _, key := range sortedKeys(children) {
			if widget, ok := children[key].(map[string]any); ok && widget["title"] == name {
				matches = append(matches, key)
			}
		}
		switch len(matches) {
		case 0:
			return "", "", fmt.Errorf("no widget has the title or key %q", name)
		case 1:
			id = matches[0]
		default:
			return "", "", fmt.Errorf("%d widgets have the title %q: use the key of the widget (%s)", len(matches), name, strings.Join(matches, ", "))
		}
	}
	widget, _ := children[id].(map[string]any)
	if property = widgetFileKey(widget); property == "" {
		return "", "", fmt.Errorf("widget %q can not have a file (only image and Markdown widgets can)", name)
	}
	return id, property, nil
}

// widgetFileKey returns the key in the configuration of a widget which holds
// the ID of its file ("": not an image or Markdown widget)
func widgetFileKey(widget map[string]any) string {
	component, _ := widget["componentId"].(string)
	if component == "" {
		component, _ = widget["name"].(string) // older widgets
	}
	return dashboardFileKeys[strings.ToLower(component)]
}

// setWidgetConfig sets a value in the configuration of a widget (nil: removes
// it)
func setWidgetConfig(content map[string]any, id, key string, value any) {
	children := content[dashboardChildren].(map[string]any)
	widget := children[id].(map[string]any)
	config, ok := widget["config"].(map[string]any)
	if !ok {
		config = map[string]any{}
		widget["config"] = config
	}
	if value == nil {
		delete(config, key)
		return
	}
	config[key] = value
}

// reuseDashboardFiles sets the ID of the files which the widgets in the
// tenant already have in the desired widgets, and returns the files which are
// new or differ. In a dry run those get a placeholder.
func (s *Syncer) reuseDashboardFiles(ctx context.Context, client *api.Client, files []dashboardFile, desired, current map[string]any) (uploads []dashboardFile, err error) {
	children, _ := current[dashboardChildren].(map[string]any)
	for _, file := range files {
		widget, _ := children[file.widget].(map[string]any)
		config, _ := widget["config"].(map[string]any)
		if id, _ := config[file.property].(string); id != "" && file.path != "" {
			same, err := storedFileMatches(ctx, client, id, file.path)
			if err != nil {
				return nil, fmt.Errorf("widget %q: %w", file.widget, err)
			}
			if same {
				setWidgetConfig(desired, file.widget, file.property, id)
				continue
			}
		}
		if s.DryRun {
			setWidgetConfig(desired, file.widget, file.property, "(new file)")
		}
		uploads = append(uploads, file)
	}
	return uploads, nil
}

// uploadDashboardFiles uploads files and sets their IDs in the widgets. When
// one fails, those uploaded before are deleted again.
func (s *Syncer) uploadDashboardFiles(ctx context.Context, files []dashboardFile, desired map[string]any) (ids []string, err error) {
	for _, file := range files {
		hash, err := fileSHA256(file.path)
		if err == nil {
			result := s.Client.Binaries.Create(ctx, core.UploadFileOptions{
				FilePath:    file.path,
				Name:        file.filename,
				ContentType: dashboardFileType(file.filename),
				Properties: map[string]any{
					// As the UI uploads the image of a type dashboard
					"c8y_SHA256":            hash,
					dashboardGlobalFragment: map[string]any{},
					SyncToolFragment:        syncMeta(),
				},
			})
			err = result.Err
			if err == nil {
				ids = append(ids, result.Data.ID())
				setWidgetConfig(desired, file.widget, file.property, result.Data.ID())
			}
		}
		if err != nil {
			for _, id := range ids {
				if result := s.Client.Binaries.Delete(ctx, id); result.Err != nil {
					err = fmt.Errorf("%w; the uploaded file %s could not be deleted: %w", err, id, result.Err)
				}
			}
			return nil, fmt.Errorf("%s: %w", file.filename, err)
		}
	}
	return ids, nil
}

// dashboardFileType returns the content type of an image or Markdown file,
// which a browser needs to show an image such as an SVG
func dashboardFileType(filename string) string {
	extension := strings.ToLower(filepath.Ext(filename))
	if extension == ".md" {
		return "text/markdown"
	}
	return cmp.Or(mime.TypeByExtension(extension), "application/octet-stream")
}

// dashboardLookup finds the IDs behind the names in the dashboards. Each list
// is read once per section run, and only when a dashboard needs it.
type dashboardLookup struct {
	// plannedRoles are the global roles which an earlier section of a dry
	// run would create
	plannedRoles []string
	roles        map[string]string
	library      []libraryEntry
	libraryRead  bool
}

// roleIDs returns the IDs of global roles as the UI stores them (numbers).
// The name stands for the ID of a role which a dry run would create.
func (l *dashboardLookup) roleIDs(ctx context.Context, client *api.Client, names []string) ([]any, error) {
	if l.roles == nil {
		roles, err := globalRoleNames(ctx, client)
		if err != nil {
			return nil, err
		}
		l.roles = map[string]string{}
		for id, name := range roles {
			l.roles[name] = id
		}
	}
	var ids []any
	for _, name := range names {
		id, ok := l.roles[name]
		if !ok {
			if slices.Contains(l.plannedRoles, name) {
				ids = append(ids, name)
				continue
			}
			return nil, fmt.Errorf("global role %q: not found", name)
		}
		number, err := strconv.Atoi(id)
		if err != nil {
			return nil, fmt.Errorf("global role %q: invalid id %q", name, id)
		}
		if !slices.Contains(ids, any(number)) {
			ids = append(ids, number)
		}
	}
	return ids, nil
}

// globalRoleNames returns the names of the global roles by ID
func globalRoleNames(ctx context.Context, client *api.Client) (map[string]string, error) {
	names := map[string]string{}
	groups := client.UserGroups.ListAll(ctx, usergroups.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
	})
	for group, err := range groups.Items() {
		if err != nil {
			return nil, fmt.Errorf("list global roles: %w", err)
		}
		names[group.ID()] = group.Name()
	}
	return names, nil
}

// libraryEntry is an entry of the data point library
type libraryEntry struct {
	id, label, fragment, series string
}

// listLibrary reads the data point library
func listLibrary(ctx context.Context, client *api.Client) ([]libraryEntry, error) {
	opts := managedobjects.ListOptions{
		Query:             model.NewInventoryQuery().HasFragment("c8y_Kpi").AddOrderBy("creationTime").Build(),
		PaginationOptions: pagination.PaginationOptions{PageSize: 1000},
	}
	var entries []libraryEntry
	for item, err := range client.ManagedObjects.ListAll(ctx, opts).Items() {
		if err != nil {
			return nil, fmt.Errorf("list the data point library: %w", err)
		}
		entries = append(entries, libraryEntry{
			id:       item.ID(),
			label:    item.Get("c8y_Kpi.label").String(),
			fragment: item.Get("c8y_Kpi.fragment").String(),
			series:   item.Get("c8y_Kpi.series").String(),
		})
	}
	return entries, nil
}

// linkLibrary replaces the names of data point library entries in the desired
// widgets with their IDs in the tenant. An entry the tenant does not have is
// left out and named in a note: the data point has all settings itself, the
// link only keeps it up to date with the library. Links in the current
// widgets to entries which no longer exist are removed as well, so they do
// not count as a difference.
func (l *dashboardLookup) linkLibrary(ctx context.Context, client *api.Client, desired, current map[string]any) (notes []string, err error) {
	wanted, linked := libraryLinks(desired[dashboardChildren]), libraryLinks(current[dashboardChildren])
	if len(wanted) == 0 && len(linked) == 0 {
		return nil, nil
	}
	if !l.libraryRead {
		if l.library, err = listLibrary(ctx, client); err != nil {
			return nil, err
		}
		l.libraryRead = true
	}
	currentIDs := map[string]bool{}
	for _, datapoint := range linked {
		id := fmt.Sprint(datapoint[dashboardTemplate])
		if slices.ContainsFunc(l.library, func(entry libraryEntry) bool { return entry.id == id }) {
			currentIDs[id] = true
			continue
		}
		delete(datapoint, dashboardTemplate)
	}
	var missing []string
	for _, datapoint := range wanted {
		label := libraryLabel(datapoint)
		if id := findLibraryEntry(l.library, label, datapoint, currentIDs); id != "" {
			datapoint[dashboardTemplate] = id
			continue
		}
		delete(datapoint, dashboardTemplate)
		if !slices.Contains(missing, label) {
			missing = append(missing, label)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		notes = append(notes, "not linked, since the data point library has no entry: "+strings.Join(missing, ", "))
	}
	return notes, nil
}

// libraryLinks returns the data points with a link to the library
func libraryLinks(value any) []map[string]any {
	var links []map[string]any
	switch v := value.(type) {
	case map[string]any:
		if !isEmptyValue(v[dashboardTemplate]) {
			links = append(links, v)
		}
		for _, key := range sortedKeys(v) {
			links = append(links, libraryLinks(v[key])...)
		}
	case []any:
		for _, item := range v {
			links = append(links, libraryLinks(item)...)
		}
	}
	return links
}

// libraryLabel returns the label of the library entry a data point links to.
// An ID, as in a file the UI exports, can be of another tenant: the label of
// the data point is used then, which the UI copies from the entry.
func libraryLabel(datapoint map[string]any) string {
	name := fmt.Sprint(integralNumbers(datapoint[dashboardTemplate]))
	if isNumericID(name) {
		label, _ := datapoint["label"].(string)
		return cmp.Or(label, name)
	}
	return name
}

// isNumericID reports whether a value looks like the ID of a managed object
func isNumericID(value string) bool {
	return value != "" && strings.Trim(value, "0123456789") == ""
}

// findLibraryEntry returns the ID of the entry with the label ("" when there
// is none). Labels are not unique: an entry the dashboard already links to
// goes first, then one with the measurement of the data point, then the
// oldest.
func findLibraryEntry(library []libraryEntry, label string, datapoint map[string]any, linked map[string]bool) string {
	var best string
	bestScore := -1
	for _, entry := range library {
		if entry.label != label {
			continue
		}
		score := 0
		if linked[entry.id] {
			score += 2
		}
		if entry.fragment == datapoint["fragment"] && entry.series == datapoint["series"] {
			score++
		}
		if score > bestScore {
			best, bestScore = entry.id, score
		}
	}
	return best
}

// checkDashboardFiles checks that a source selects exactly one file
func checkDashboardFiles(files []ResolvedFile) error {
	if len(files) == 1 {
		return nil
	}
	names := make([]string, len(files))
	for i, file := range files {
		names[i] = file.Filename
	}
	return fmt.Errorf("the source of a dashboard must select exactly one file, but it selects %d: %s", len(files), strings.Join(names, ", "))
}

// loadDashboardFile reads the dashboard in a JSON or YAML file: the content
// of the c8y_Dashboard fragment, as the UI exports it, or a managed object
// with the fragment
func loadDashboardFile(spec DashboardSpec, path string) (content map[string]any, files []dashboardFile, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var declared DashboardContent
	if json.Valid(raw) {
		err = json.Unmarshal(raw, &declared)
	} else {
		err = yaml.Unmarshal(raw, &declared)
	}
	if err != nil {
		return nil, nil, err
	}
	if fragment, ok := declared[dashboardFragment].(map[string]any); ok {
		declared = fragment
	}
	if len(declared) == 0 {
		return nil, nil, fmt.Errorf("the file has no dashboard")
	}
	content, files, errs := declaredDashboard(spec, declared)
	if len(errs) > 0 {
		return nil, nil, errors.New(strings.Join(errs, "; "))
	}
	return content, files, nil
}

// validateDashboardContent checks the declared c8y_Dashboard settings. The
// messages start with the path of the setting.
func validateDashboardContent(content map[string]any) []string {
	var errs []string
	if roles, ok := content[dashboardGlobalRoles].([]any); ok && len(roles) > 0 {
		errs = append(errs, dashboardGlobalRoles+": the IDs of global roles differ between tenants (set globalRoles of the entry to their names)")
	}
	children, ok := content[dashboardChildren]
	if !ok || children == nil {
		return errs
	}
	widgets, ok := children.(map[string]any)
	if !ok {
		return append(errs, dashboardChildren+": must be an object with the widgets by their ID")
	}
	for _, id := range sortedKeys(widgets) {
		label := dashboardChildren + "." + id
		widget, ok := widgets[id].(map[string]any)
		if !ok {
			errs = append(errs, label+": must be an object")
			continue
		}
		if key := dashboardTenantReference(widget); key != "" {
			errs = append(errs, fmt.Sprintf("%s: %s", label, dashboardReferenceHint(widget, key)))
		}
	}
	return errs
}

// dashboardReferenceHint says what to do about a reference to a file or
// device of one tenant in a widget
func dashboardReferenceHint(widget map[string]any, key string) string {
	if key == widgetFileKey(widget) {
		return key + " is the ID of a file in one tenant (add the file of the widget to files of the entry)"
	}
	return key + " refers to a file or device of one tenant and can not be set (remove the widget)"
}

// dashboardTenantReference returns the first key in a widget which refers to
// an uploaded file or a device of one tenant ("" when there is none)
func dashboardTenantReference(value any) string {
	switch v := value.(type) {
	case map[string]any:
		for _, key := range sortedKeys(v) {
			if slices.Contains(dashboardDeviceKeys, key) {
				continue // replaced by the UI
			}
			if slices.Contains(dashboardTenantKeys, key) && !isEmptyValue(v[key]) {
				return key
			}
			if found := dashboardTenantReference(v[key]); found != "" {
				return found
			}
		}
	case []any:
		for _, item := range v {
			if found := dashboardTenantReference(item); found != "" {
				return found
			}
		}
	}
	return ""
}

// isEmptyValue reports whether a decoded JSON value is null or empty
func isEmptyValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case map[string]any:
		return len(v) == 0
	case []any:
		return len(v) == 0
	default:
		return false
	}
}

// replaceDashboardDevices returns a copy of a widget configuration with every
// device object replaced
func replaceDashboardDevices(value any, replace func(device map[string]any) map[string]any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			if device, ok := item.(map[string]any); ok && slices.Contains(dashboardDeviceKeys, key) {
				out[key] = replace(device)
				continue
			}
			out[key] = replaceDashboardDevices(item, replace)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = replaceDashboardDevices(item, replace)
		}
		return out
	default:
		return value
	}
}

// viewedDashboardDevice stands for the viewed device in the tenant. The UI
// only replaces a device which is set.
func viewedDashboardDevice(map[string]any) map[string]any {
	return map[string]any{"id": "0", "name": "viewed device"}
}

// noDashboardDevice stands for the viewed device in a manifest and when
// dashboards are compared: which device is set does not matter
func noDashboardDevice(map[string]any) map[string]any {
	return map[string]any{}
}

// dashboardWidgets returns the widgets of c8y_Dashboard settings with their
// IDs filled in, and whether the settings have widgets as an object
func dashboardWidgets(content map[string]any, replace func(map[string]any) map[string]any) (map[string]any, bool) {
	children, ok := content[dashboardChildren].(map[string]any)
	if !ok {
		return nil, false
	}
	widgets := make(map[string]any, len(children))
	for id, child := range children {
		if widget, ok := replaceDashboardDevices(child, replace).(map[string]any); ok {
			if widget["id"] == nil {
				widget["id"] = id
			}
			widgets[id] = widget
			continue
		}
		widgets[id] = child
	}
	return widgets, true
}

// desiredDashboard returns the c8y_Dashboard settings to write for an entry:
// the declared ones without the settings the UI maintains, with the name and
// device type of the entry
func desiredDashboard(spec DashboardSpec, content map[string]any) map[string]any {
	desired := map[string]any{}
	for key, value := range content {
		if !slices.Contains(dashboardBookkeeping, key) {
			desired[key] = value
		}
	}
	if widgets, ok := dashboardWidgets(content, viewedDashboardDevice); ok {
		desired[dashboardChildren] = widgets
	} else {
		delete(desired, dashboardChildren) // null: left alone
	}
	desired["name"] = spec.Name
	desired["deviceType"] = true
	desired["deviceTypeValue"] = spec.DeviceType
	return desired
}

// dashboardBody is the managed object of a new dashboard
func dashboardBody(spec DashboardSpec, desired map[string]any) map[string]any {
	content := map[string]any{
		"icon":            dashboardDefaultIcon,
		"priority":        dashboardDefaultPriority,
		dashboardChildren: map[string]any{},
	}
	if _, ok := desired[dashboardChildren]; !ok {
		content[dashboardColumns] = 24
	}
	for key, value := range desired {
		content[key] = value
	}
	body := map[string]any{
		"name":            spec.Name,
		dashboardFragment: content,
		dashboardTypeMarkerPrefix + spec.DeviceType: map[string]any{},
		// Users see the dashboard without the permission to read the
		// inventory, like a type dashboard created in the UI
		dashboardGlobalFragment: map[string]any{},
		SyncToolFragment:        syncMeta(),
	}
	if len(spec.Applications) > 0 {
		body[dashboardApplicationsFragment] = spec.Applications
	}
	return body
}

// dashboardDiff returns the body to update an existing dashboard with and
// the names of the settings which differ (none: nothing to update). Only
// settings in the manifest are managed; each is compared and replaced as a
// whole. For the widgets this means that a widget which is not in the
// manifest is removed, except one with a file or device of the tenant, which
// an export can leave out. current is the c8y_Dashboard of the existing
// dashboard without broken links to the data point library.
//
// If the UI keeps versions of the dashboard, the update becomes a version as
// well, so the one it overwrites can be restored in the UI.
func dashboardDiff(spec DashboardSpec, desired map[string]any, existing jsonmodels.ManagedObject, current map[string]any) (body map[string]any, names []string) {
	// Cumulocity replaces a fragment as a whole: start from all settings
	content := cloneMap(current)

	for key, value := range desired {
		if key == dashboardChildren {
			continue
		}
		if sameJSON(value, current[key]) || (key == dashboardGlobalRoles && sameIDs(value, current[key])) {
			continue
		}
		content[key] = value
		names = append(names, key)
	}

	if widgets, ok := desired[dashboardChildren].(map[string]any); ok {
		widgets = cloneMap(widgets)
		currentWidgets, _ := current[dashboardChildren].(map[string]any)
		for id, widget := range currentWidgets {
			if _, declared := widgets[id]; !declared && dashboardTenantReference(widget) != "" {
				widgets[id] = widget
			}
		}
		want, _ := dashboardWidgets(map[string]any{dashboardChildren: widgets}, noDashboardDevice)
		have, _ := dashboardWidgets(current, noDashboardDevice)
		if !sameJSON(want, have) {
			content[dashboardChildren] = widgets
			names = append(names, "widgets")
		}
		// The position and size of the widgets count in columns, and the UI
		// reads a dashboard without this setting as one with 12 columns: it
		// belongs to the declared widgets, also when it is not declared
		if _, declared := desired[dashboardColumns]; !declared && current[dashboardColumns] != nil {
			delete(content, dashboardColumns)
			names = append(names, dashboardColumns)
		}
	}

	body = map[string]any{}
	if len(names) > 0 {
		sort.Strings(names)
		body[dashboardFragment] = content
		if versions, _ := existing.Get(dashboardHistoryFragment).Value().([]any); len(versions) > 0 {
			content["created"] = time.Now().UTC().Format(time.RFC3339)
			content["author"] = "tenant-sync"
			content["historyDescription"] = map[string]any{"changeType": "update", "dashboardSettingChanges": names}
			versions = append([]any{content}, versions...)
			body[dashboardHistoryFragment] = versions[:min(len(versions), dashboardHistoryLimit)]
		}
	}
	if len(spec.Applications) > 0 && !sameStringSet(spec.Applications, dashboardApplications(existing)) {
		body[dashboardApplicationsFragment] = spec.Applications
		names = append(slices.Clone(names), "applications")
	}
	sort.Strings(names)
	return body, names
}

// sameJSON reports whether two values are the same when written as JSON
func sameJSON(a, b any) bool {
	normalize := func(value any) (out any) {
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
		return out
	}
	return reflect.DeepEqual(normalize(a), normalize(b))
}

// sameIDs reports whether two lists have the same IDs in any order
func sameIDs(a, b any) bool {
	ids := func(value any) (out []string, ok bool) {
		list, ok := value.([]any)
		for _, id := range list {
			out = append(out, fmt.Sprint(integralNumbers(id)))
		}
		return out, ok
	}
	listA, okA := ids(a)
	listB, okB := ids(b)
	return okA && okB && sameStringSet(listA, listB)
}

func sameStringSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

// dashboardApplications returns the keys of the applications which show the
// dashboard (nil: all applications)
func dashboardApplications(item jsonmodels.ManagedObject) []string {
	var keys []string
	for _, key := range item.Get(dashboardApplicationsFragment).Array() {
		keys = append(keys, key.String())
	}
	return keys
}

// isTypeDashboard reports whether a managed object is a dashboard of the
// device type, as the UI decides it
func isTypeDashboard(item jsonmodels.ManagedObject, deviceType string) bool {
	if deviceType == "" || item.Get(dashboardFragment+".deviceTypeValue").String() != deviceType {
		return false
	}
	marker := item.Get(gjson.Escape(dashboardTypeMarkerPrefix + deviceType))
	return marker.Exists() && marker.Type != gjson.Null
}

// findDashboard looks up a device type dashboard by name and device type.
// Several matches are an error: the manifest can not tell which one is meant.
func findDashboard(ctx context.Context, client *api.Client, name, deviceType string) (*jsonmodels.ManagedObject, error) {
	opts := managedobjects.ListOptions{
		Query:             fmt.Sprintf("has(%s) and name eq '%s'", dashboardFragment, escapeQueryValue(name)),
		PaginationOptions: pagination.PaginationOptions{PageSize: dashboardPageSize},
	}
	var matches []jsonmodels.ManagedObject
	seen := map[string]bool{}
	for item, err := range client.ManagedObjects.ListAll(ctx, opts).Items() {
		if err != nil {
			return nil, fmt.Errorf("query dashboards: %w", err)
		}
		// The query language treats * as a wildcard and may not match the
		// case exactly: keep exact matches only
		if seen[item.ID()] || item.Name() != name || !isTypeDashboard(item, deviceType) {
			continue
		}
		seen[item.ID()] = true
		matches = append(matches, item)
	}
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return &matches[0], nil
	default:
		ids := make([]string, 0, len(matches))
		for _, match := range matches {
			ids = append(ids, match.ID())
		}
		sort.Strings(ids)
		return nil, fmt.Errorf("%d dashboards named %q for the device type %q (ids: %s): rename or remove the duplicates so the dashboard is unique",
			len(ids), name, deviceType, strings.Join(ids, ", "))
	}
}
