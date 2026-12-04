package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/ui/applicationplugins"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/ui/plugins"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
	"github.com/tidwall/gjson"
)

// SyncExtensions uploads UI extensions (plugin packages) into the tenant
// running the sync. An extension is created when missing and a version is
// only uploaded when the source version is not on the extension yet. The
// extensions are owned by the tenant running the sync, so the work happens
// once per run, not once per target.
func (s *Syncer) SyncExtensions(ctx context.Context, specs []ExtensionSpec) error {
	for _, spec := range specs {
		// Another target applying the extension at the same time waits
		// until it is uploaded
		s.onceForKey("extension", spec.Name, func(root *Syncer) *map[string]bool { return &root.extensionsDone }, func() {
			s.syncExtension(ctx, spec)
		})
	}
	return nil
}

// syncExtension applies one extension of the extensions section (once per
// run)
func (s *Syncer) syncExtension(ctx context.Context, spec ExtensionSpec) {
	if s.DryRun {
		detail := "create if missing, upload the source version if it is not on the extension yet"
		if tags := spec.tagsOrDefault(); len(tags) > 0 || spec.WebSdkStableTag {
			if spec.WebSdkStableTag {
				tags = append(slices.Clone(tags), "<web SDK major>-stable")
			}
			detail += ", move the tags " + strings.Join(tags, ", ") + " to it"
		}
		if spec.Availability != "" {
			detail += ", availability " + spec.Availability
		}
		s.record(SectionExtensions, spec.Name, ActionPlanned, detail, nil)
		return
	}
	s.ensureExtension(ctx, spec)
}

// ensureExtension creates the extension when missing and uploads the source
// as a new version when the version is not on the extension yet
func (s *Syncer) ensureExtension(ctx context.Context, spec ExtensionSpec) {
	owner := s.baseTenant(ctx)
	if owner == "" {
		s.record(SectionExtensions, spec.Name, ActionFailed, "lookup",
			fmt.Errorf("could not read the tenant running the sync (the owner of the extension)"))
		return
	}

	// List the source without downloading to read the version
	probe := *s.Resolver
	probe.SkipDownload = true
	listed, err := probe.Resolve(spec.Source)
	if err != nil {
		s.recordExtensionSourceError(spec, err)
		return
	}
	if len(listed) != 1 {
		s.record(SectionExtensions, spec.Name, ActionFailed, "",
			fmt.Errorf("extension source must resolve to exactly one file, got %d (narrow it down with github.assets or github.tags)", len(listed)))
		return
	}
	version := archiveVersion(listed[0])

	existing, err := s.ownedExtension(ctx, spec.Name, owner)
	if err != nil {
		s.record(SectionExtensions, spec.Name, ActionFailed, "lookup", err)
		return
	}
	// changed describes the availability change of an existing extension,
	// which is made before any upload
	changed := ""
	if existing != nil {
		changed, err = s.syncExtensionAvailability(ctx, spec, *existing)
		if err != nil {
			s.record(SectionExtensions, spec.Name, ActionFailed, "set availability "+spec.Availability, err)
			return
		}
	}
	if existing != nil && version != "" && hasExtensionVersion(*existing, version) {
		s.recordUploadedExtension(ctx, spec, *existing, version, changed)
		return
	}

	files, ok := s.resolveSource(SectionExtensions, spec.Name, spec.Source)
	if !ok {
		return
	}
	if len(files) != 1 || files[0].Path == "" {
		s.record(SectionExtensions, spec.Name, ActionFailed, "",
			fmt.Errorf("extension source must provide exactly one local file (url/linkOnly sources are not supported for extensions)"))
		return
	}

	manifest := extensionArchiveManifest{}
	if err := plugins.GetManifestContents(files[0].Path, &manifest); err != nil {
		s.record(SectionExtensions, spec.Name, ActionFailed, "read "+files[0].Filename, err)
		return
	}
	if manifest.Name != "" && !sameName(manifest.Name, spec.Name) {
		s.record(SectionExtensions, spec.Name, ActionFailed, "",
			fmt.Errorf("%s contains the extension %q, not %q", files[0].Filename, manifest.Name, spec.Name))
		return
	}
	if manifest.Version != "" {
		// The version in the archive wins over the one in the filename
		version = manifest.Version
	}
	if version == "" {
		s.record(SectionExtensions, spec.Name, ActionFailed, "",
			fmt.Errorf("no version found in %s (neither in the filename nor in its cumulocity.json)", files[0].Filename))
		return
	}
	if existing != nil && hasExtensionVersion(*existing, version) {
		s.recordUploadedExtension(ctx, spec, *existing, version, changed)
		return
	}

	created := false
	appID := ""
	if existing != nil {
		appID = existing.ID()
	} else {
		plugin := plugins.NewPlugin(spec.Name)
		if manifest.Key != "" {
			plugin.Key = manifest.Key
		}
		if manifest.ContextPath != "" {
			plugin.ContextPath = manifest.ContextPath
		}
		if manifest.Package != "" {
			plugin.Manifest.WithPackage(manifest.Package)
		}
		plugin.Availability = spec.Availability
		result := s.Client.UIPlugins.Create(ctx, plugin)
		if result.Err != nil {
			s.record(SectionExtensions, spec.Name, ActionFailed, "create extension", result.Err)
			return
		}
		appID = result.Data.ID()
		created = true
	}

	tags, err := spec.wantedTags(manifest.WebSdkVersion)
	if err != nil {
		s.record(SectionExtensions, spec.Name, ActionFailed, "read "+files[0].Filename, err)
		return
	}
	s.invalidateExtensionCatalog() // the extension or its versions change
	upload := s.Client.Applications.Versions.CreateFromFile(ctx, appID, files[0].Path, version, tags)
	if upload.Err != nil {
		s.record(SectionExtensions, spec.Name, ActionFailed, "upload version "+version, upload.Err)
		return
	}

	detail := fmt.Sprintf("uploaded version %s (%s)", version, files[0].Filename) + changed
	if existing != nil && len(tags) > 0 {
		// The new version carries the tags: take them off the other
		// versions. The extension is read again, since the platform moves
		// the latest tag to an uploaded version itself.
		uploaded, err := s.ownedExtension(ctx, spec.Name, owner)
		if err == nil && uploaded != nil {
			var moved string
			moved, _, err = s.alignExtensionTags(ctx, *uploaded, version, tags)
			detail += moved
		}
		if err != nil {
			s.record(SectionExtensions, spec.Name, ActionFailed, detail, err)
			return
		}
	}
	if created || slices.Contains(tags, applicationplugins.VersionLatest) {
		// Like the extensions uploaded in the Administration application, the
		// latest version is the active one
		if result := s.Client.UIPlugins.Activate(ctx, appID, upload.Data.BinaryID()); result.Err != nil {
			s.record(SectionExtensions, spec.Name, ActionFailed, detail+"; activate version "+version, result.Err)
			return
		}
	}
	if created {
		s.record(SectionExtensions, spec.Name, ActionCreated, "created and "+detail, nil)
	} else {
		s.record(SectionExtensions, spec.Name, ActionUpdated, detail, nil)
	}
}

// recordExtensionSourceError records a failed source resolution (skipped for
// optional sources with nothing to do)
func (s *Syncer) recordExtensionSourceError(spec ExtensionSpec, err error) {
	if spec.Source.Optional && errors.Is(err, ErrNothingToDo) {
		s.record(SectionExtensions, spec.Name, ActionSkipped, err.Error(), nil)
		return
	}
	s.record(SectionExtensions, spec.Name, ActionFailed, "resolve source", err)
}

// extensionCatalog lists the extensions the tenant can install: its own and
// the shared ones. The list is read once and read again after an extension
// was created or uploaded.
func (s *Syncer) extensionCatalog(ctx context.Context) (catalog []jsonmodels.UIPlugin, err error) {
	if own := s.targetCatalog; own != nil {
		// The catalog of the target tenant, read for this target only
		if own.plugins == nil {
			if own.plugins, err = s.readExtensionCatalog(ctx); err != nil {
				return nil, err
			}
		}
		return own.plugins, nil
	}

	// Targets which need the catalog at the same time wait for one read
	st := s.state()
	st.once("extensionCatalog", func() bool {
		catalog = st.root.extensionCache
		return catalog != nil
	}, func() {
		st.mu.Lock()
		generation := st.catalogGeneration
		st.mu.Unlock()
		catalog, err = s.readExtensionCatalog(ctx)
		if err != nil {
			return
		}
		st.mu.Lock()
		if st.catalogGeneration == generation {
			st.root.extensionCache = catalog
		}
		st.mu.Unlock()
	})
	return catalog, err
}

// readExtensionCatalog reads the extensions the tenant of ctx can install:
// its own and the shared ones
func (s *Syncer) readExtensionCatalog(ctx context.Context) ([]jsonmodels.UIPlugin, error) {
	catalog := []jsonmodels.UIPlugin{}
	seen := map[string]bool{}
	for _, opt := range []plugins.ListOptions{
		{Type: "HOSTED"},
		{Availability: "SHARED"},
	} {
		opt.PaginationOptions = pagination.PaginationOptions{PageSize: 2000}
		for plugin, err := range s.Client.UIPlugins.List(ctx, opt).Items() {
			if err != nil {
				return nil, err
			}
			if !seen[plugin.ID()] {
				seen[plugin.ID()] = true
				catalog = append(catalog, plugin)
			}
		}
	}
	return catalog, nil
}

// ownedExtension returns the extension of the given name (ignoring case)
// owned by the owner tenant (nil if none)
func (s *Syncer) ownedExtension(ctx context.Context, name, owner string) (*jsonmodels.UIPlugin, error) {
	catalog, err := s.extensionCatalog(ctx)
	if err != nil {
		return nil, err
	}
	for _, plugin := range catalog {
		if sameName(plugin.Name(), name) && plugin.Get("owner.tenant.id").String() == owner {
			return &plugin, nil
		}
	}
	return nil, nil
}

// visibleExtension returns the extension of the given name or context path
// (ignoring case) which the tenant can install, preferring one owned by the
// owner tenant. When there is none, the error suggests close names.
func (s *Syncer) visibleExtension(ctx context.Context, name, owner string) (*jsonmodels.UIPlugin, error) {
	catalog, err := s.extensionCatalog(ctx)
	if err != nil {
		return nil, err
	}
	var found *jsonmodels.UIPlugin
	var candidates []string
	for _, plugin := range catalog {
		candidates = append(candidates, plugin.Name(), plugin.ContextPath())
		if !sameName(plugin.Name(), name) && !sameName(plugin.ContextPath(), name) {
			continue
		}
		if plugin.Get("owner.tenant.id").String() == owner {
			return &plugin, nil
		}
		if found == nil {
			found = &plugin
		}
	}
	if found == nil {
		return nil, errExtensionNotFound{name: name, suggestions: suggestNames(name, candidates, 3)}
	}
	return found, nil
}

// errExtensionNotFound is returned for an extension the tenant can't install
type errExtensionNotFound struct {
	name        string
	suggestions []string
}

func (e errExtensionNotFound) Error() string {
	if len(e.suggestions) > 0 {
		return fmt.Sprintf("extension %q not found%s", e.name, didYouMean(e.suggestions))
	}
	return fmt.Sprintf("extension %q not found (upload it with the extensions section, or check its name or context path in the Extensions page of the Administration application)", e.name)
}

// syncExtensionAvailability sets the availability of an existing extension
// when the entry sets one which differs. It returns the change for the
// detail of the entry ("" when nothing changed).
func (s *Syncer) syncExtensionAvailability(ctx context.Context, spec ExtensionSpec, plugin jsonmodels.UIPlugin) (string, error) {
	current := plugin.Get("availability").String()
	if spec.Availability == "" || current == spec.Availability {
		return "", nil
	}
	s.invalidateExtensionCatalog()
	if result := s.Client.UIPlugins.Update(ctx, plugin.ID(), &plugins.Plugin{Availability: spec.Availability}); result.Err != nil {
		return "", result.Err
	}
	if current == "" {
		return "; availability set to " + spec.Availability, nil
	}
	return fmt.Sprintf("; availability %s -> %s", current, spec.Availability), nil
}

// recordUploadedExtension records an extension whose version is already
// uploaded. The tags of the entry are moved to the version, and the version
// is activated when the latest tag moved to it. An extension without an
// active version (uploaded by earlier versions of the tool) gets the version
// with the latest tag activated. changed is the availability change made
// before (see syncExtensionAvailability).
func (s *Syncer) recordUploadedExtension(ctx context.Context, spec ExtensionSpec, plugin jsonmodels.UIPlugin, version, changed string) {
	detail := "version " + version + " already uploaded" + changed

	webSdkVersion := ""
	if spec.WebSdkStableTag {
		manifest, err := s.extensionManifest(ctx, plugin.ContextPath(), version)
		if err != nil {
			s.record(SectionExtensions, spec.Name, ActionFailed, detail, err)
			return
		}
		webSdkVersion = manifest.Get("webSdkVersion").String()
	}
	tags, err := spec.wantedTags(webSdkVersion)
	if err != nil {
		s.record(SectionExtensions, spec.Name, ActionFailed, detail, fmt.Errorf("version %s: %w", version, err))
		return
	}
	moved, latestMoved, err := s.alignExtensionTags(ctx, plugin, version, tags)
	detail += moved
	if err != nil {
		s.record(SectionExtensions, spec.Name, ActionFailed, detail, err)
		return
	}

	active := ""
	switch {
	case latestMoved:
		// As for an upload with the latest tag, the latest version is the
		// active one
		active = version
	case plugin.ActiveVersionID() == "":
		active = resolveExtensionVersion(plugin, applicationplugins.VersionLatest)
		if active == "" {
			active = version
		}
	}
	binaryID := extensionBinaryID(plugin, active)
	if active == "" || binaryID != "" && binaryID == plugin.ActiveVersionID() {
		action := ActionUnchanged
		if changed != "" || moved != "" {
			action = ActionUpdated
		}
		s.record(SectionExtensions, spec.Name, action, detail, nil)
		return
	}
	if binaryID == "" {
		s.record(SectionExtensions, spec.Name, ActionFailed, detail, fmt.Errorf("no binary found for version %s to activate", active))
		return
	}
	s.invalidateExtensionCatalog()
	if result := s.Client.UIPlugins.Activate(ctx, plugin.ID(), binaryID); result.Err != nil {
		s.record(SectionExtensions, spec.Name, ActionFailed, detail+"; activate version "+active, result.Err)
		return
	}
	s.record(SectionExtensions, spec.Name, ActionUpdated, detail+"; activated version "+active, nil)
}

// extensionBinaryID returns the binary of a version of the extension ("" if
// none)
func extensionBinaryID(plugin jsonmodels.UIPlugin, version string) string {
	for _, v := range plugin.Get("applicationVersions").Array() {
		if v.Get("version").String() == version {
			return v.Get("binaryId").String()
		}
	}
	return ""
}

// alignExtensionTags makes the version carry the tags and takes them off the
// other versions of the extension. The latest tag is only taken off another
// version after the version holds it, so the extension always has a latest
// version; the other tags are taken off first, so no two versions hold one.
// A version which is not on the plugin yet (just uploaded) already holds the
// tags. It returns the change for the detail of the entry ("" when nothing
// changed) and whether the latest tag was added to the version.
func (s *Syncer) alignExtensionTags(ctx context.Context, plugin jsonmodels.UIPlugin, version string, tags []string) (string, bool, error) {
	if len(tags) == 0 {
		return "", false, nil
	}
	type tagChange struct {
		version string
		keep    []string
		removed []string
	}
	var before, after []tagChange
	var current []string
	found := false
	for _, v := range plugin.Get("applicationVersions").Array() {
		have := []string{}
		for _, t := range v.Get("tags").Array() {
			have = append(have, t.String())
		}
		if v.Get("version").String() == version {
			current, found = have, true
			continue
		}
		change := tagChange{version: v.Get("version").String(), keep: []string{}}
		for _, t := range have {
			if slices.Contains(tags, t) {
				change.removed = append(change.removed, t)
			} else {
				change.keep = append(change.keep, t)
			}
		}
		switch {
		case len(change.removed) == 0:
		case slices.Contains(change.removed, applicationplugins.VersionLatest):
			after = append(after, change)
		default:
			before = append(before, change)
		}
	}
	if !found {
		current = tags
	}
	var added []string
	for _, t := range tags {
		if !slices.Contains(current, t) {
			added = append(added, t)
		}
	}
	if len(before) == 0 && len(after) == 0 && len(added) == 0 {
		return "", false, nil
	}

	s.invalidateExtensionCatalog() // the tags of the versions change
	removed := ""
	untag := func(changes []tagChange) error {
		for _, c := range changes {
			if result := s.Client.Applications.Versions.Update(ctx, plugin.ID(), c.version, c.keep); result.Err != nil {
				return fmt.Errorf("remove the tags %s from version %s: %w", strings.Join(c.removed, ", "), c.version, result.Err)
			}
			removed += fmt.Sprintf("; tags %s removed from %s", strings.Join(c.removed, ", "), c.version)
		}
		return nil
	}
	if err := untag(before); err != nil {
		return removed, false, err
	}
	addedDetail := ""
	if len(added) > 0 {
		if result := s.Client.Applications.Versions.Update(ctx, plugin.ID(), version, append(slices.Clone(current), added...)); result.Err != nil {
			return removed, false, fmt.Errorf("add the tags %s to version %s: %w", strings.Join(added, ", "), version, result.Err)
		}
		addedDetail = "; tags " + strings.Join(added, ", ") + " added"
	}
	err := untag(after)
	return addedDetail + removed, slices.Contains(added, applicationplugins.VersionLatest), err
}

// extensionArchiveManifest is the cumulocity.json of an extension archive
type extensionArchiveManifest struct {
	plugins.ManifestFile
	WebSdkVersion string `json:"webSdkVersion,omitempty"`
}

// tagsOrDefault returns the tags of the entry (default: latest)
func (e ExtensionSpec) tagsOrDefault() []string {
	if e.Tags == nil {
		return []string{applicationplugins.VersionLatest}
	}
	return e.Tags
}

// wantedTags returns the tags which the version of the source carries: the
// tags of the entry, plus <major>-stable from the web SDK version with
// webSdkStableTag
func (e ExtensionSpec) wantedTags(webSdkVersion string) ([]string, error) {
	tags := slices.Clone(e.tagsOrDefault())
	if !e.WebSdkStableTag {
		return tags, nil
	}
	tag, err := webSdkStableTag(webSdkVersion)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(tags, tag) {
		tags = append(tags, tag)
	}
	return tags, nil
}

// webSdkStableTag returns <major>-stable for a web SDK version such as
// 1018.0.42 (also ^1018.0.42 or v1018)
func webSdkStableTag(webSdkVersion string) (string, error) {
	trimmed := strings.TrimLeft(strings.TrimSpace(webSdkVersion), "^~>=v ")
	major, _, _ := strings.Cut(trimmed, ".")
	if major == "" || strings.Trim(major, "0123456789") != "" {
		if webSdkVersion == "" {
			return "", fmt.Errorf("webSdkStableTag is set, but the cumulocity.json has no webSdkVersion")
		}
		return "", fmt.Errorf("webSdkStableTag is set, but the webSdkVersion %q of the cumulocity.json has no major version", webSdkVersion)
	}
	return major + "-stable", nil
}

// extensionManifest returns the cumulocity.json of a version of an extension
func (s *Syncer) extensionManifest(ctx context.Context, contextPath, version string) (gjson.Result, error) {
	resp, err := s.Client.Resty().R().
		SetContext(ctx).
		SetHeader("Accept", "application/json").
		Get("/apps/" + url.PathEscape(contextPath+"@"+version) + "/cumulocity.json")
	if err != nil {
		return gjson.Result{}, fmt.Errorf("read the cumulocity.json of %s@%s: %w", contextPath, version, err)
	}
	if resp.StatusCode() >= 300 {
		return gjson.Result{}, fmt.Errorf("read the cumulocity.json of %s@%s: %s", contextPath, version, resp.Status())
	}
	return gjson.ParseBytes(resp.Bytes()), nil
}

// extensionModules returns the modules of a version of an extension, which
// are installed into a web application: the exports of the cumulocity.json of
// the version (as the Administration application does), or its remotes for
// extensions without exports
func (s *Syncer) extensionModules(ctx context.Context, contextPath, version string) ([]string, error) {
	manifest, err := s.extensionManifest(ctx, contextPath, version)
	if err != nil {
		return nil, err
	}
	var modules []string
	for _, export := range manifest.Get("exports").Array() {
		if name := export.Get("module").String(); name != "" && !slices.Contains(modules, name) {
			modules = append(modules, name)
		}
	}
	if len(modules) == 0 {
		manifest.Get("remotes").ForEach(func(_, list gjson.Result) bool {
			for _, m := range list.Array() {
				if name := m.String(); name != "" && !slices.Contains(modules, name) {
					modules = append(modules, name)
				}
			}
			return true
		})
	}
	slices.Sort(modules)
	return modules, nil
}

// hasExtensionVersion reports whether the extension has the version
func hasExtensionVersion(plugin jsonmodels.UIPlugin, version string) bool {
	return slices.ContainsFunc(plugin.Get("applicationVersions").Array(), func(v gjson.Result) bool {
		return v.Get("version").String() == version
	})
}

// resolveExtensionVersion returns the version of the extension which the
// version or tag selects ("" if none)
func resolveExtensionVersion(plugin jsonmodels.UIPlugin, versionOrTag string) string {
	for _, v := range plugin.Get("applicationVersions").Array() {
		version := v.Get("version").String()
		if version == versionOrTag || slices.ContainsFunc(v.Get("tags").Array(), func(t gjson.Result) bool { return t.String() == versionOrTag }) {
			return version
		}
	}
	return ""
}

// pendingExtension is an extension change of a web application which is
// recorded once the application is updated
type pendingExtension struct {
	item   string
	detail string
}

// syncApplicationExtensions installs, upgrades or removes the extensions of
// a web application (its config.remotes). Installed extensions which are not
// listed are kept, or removed when the list has mode exact. Only an application owned by the tenant running the sync
// can be changed, so the work happens once per run.
func (s *Syncer) syncApplicationExtensions(ctx context.Context, spec ApplicationSpec) {
	s.syncOwnedApplicationExtensions(ctx, spec, "", spec.Name)
}

// syncOwnedApplicationExtensions installs the extensions into the web
// application owned by the owner tenant (the tenant running the sync when
// empty), once per doneKey
func (s *Syncer) syncOwnedApplicationExtensions(ctx context.Context, spec ApplicationSpec, owner, doneKey string) {
	s.onceForKey("applicationExtensions", doneKey, func(root *Syncer) *map[string]bool { return &root.appExtensionsDone }, func() {
		s.installApplicationExtensions(ctx, spec, owner)
	})
}

// installApplicationExtensions installs the extensions into the web
// application owned by the owner tenant (the tenant running the sync when
// empty)
func (s *Syncer) installApplicationExtensions(ctx context.Context, spec ApplicationSpec, owner string) {
	item := func(ext ApplicationExtensionSpec) string { return spec.Name + "/" + ext.Name }
	// unlistedItem reports the extensions which are not listed (mode exact)
	unlistedItem := spec.Name + "/extensions"

	if s.DryRun {
		for _, ext := range spec.Extensions.Items {
			detail := "install " + ext.VersionOrLatest()
			if !ext.IsInstalled() {
				detail = "remove"
			}
			s.record(SectionApplications, item(ext), ActionPlanned, detail, nil)
		}
		if spec.Extensions.Exact() {
			s.record(SectionApplications, unlistedItem, ActionPlanned, "remove the installed extensions which are not listed (mode exact)", nil)
		}
		return
	}

	failAll := func(detail string, err error) {
		for _, ext := range spec.Extensions.Items {
			s.record(SectionApplications, item(ext), ActionFailed, detail, err)
		}
		if spec.Extensions.Exact() && spec.Extensions.Len() == 0 {
			s.record(SectionApplications, unlistedItem, ActionFailed, detail, err)
		}
	}

	if owner == "" {
		owner = s.baseTenant(ctx)
	}
	if owner == "" {
		failAll("lookup", fmt.Errorf("could not read the tenant running the sync"))
		return
	}
	if owner == ManagementTenant {
		failAll("", errManagementOwned(spec.Name))
		return
	}
	own, _, err := s.hostedApplicationsByName(ctx, spec.Name, owner)
	if err != nil {
		failAll("lookup", err)
		return
	}
	if own == nil {
		if spec.Source != nil {
			// The deployment failed and was already reported
			for _, ext := range spec.Extensions.Items {
				s.record(SectionApplications, item(ext), ActionSkipped, "the web application was not deployed", nil)
			}
			return
		}
		failAll("", fmt.Errorf("no web application %q owned by tenant %s: extensions can only be installed into a tenant-owned application (add a source to replace a built-in application with a tenant-owned copy)", spec.Name, owner))
		return
	}

	current := s.Client.UIApplicationPlugins.List(ctx, own.ID())
	if current.Err != nil {
		failAll("list installed extensions", current.Err)
		return
	}
	installed := map[string]applicationplugins.InstalledPlugin{}
	for _, p := range current.Data.Plugins() {
		installed[p.ContextPath] = p
	}

	install := map[string]any{}
	var remove []string
	var pending []pendingExtension
	// listed are the context paths of the listed extensions; unresolved is
	// set when a listed extension could not be matched, so mode exact can't
	// tell which installed extensions are not listed
	listed := map[string]bool{}
	unresolved := false
	for _, ext := range spec.Extensions.Items {
		plugin, err := s.visibleExtension(ctx, ext.Name, owner)
		var notFound errExtensionNotFound
		switch {
		case errors.As(err, &notFound) && ext.IsInstalled():
			s.record(SectionApplications, item(ext), ActionFailed, "", err)
			unresolved = true
			continue
		case err != nil && !errors.As(err, &notFound):
			s.record(SectionApplications, item(ext), ActionFailed, "lookup", err)
			unresolved = true
			continue
		}
		// An extension which no longer exists can still be removed by its
		// context path
		contextPath := ext.Name
		if plugin != nil {
			contextPath = plugin.ContextPath()
		}
		have, isInstalled := installed[contextPath]
		if !isInstalled && plugin == nil {
			for cp, p := range installed {
				if sameName(cp, ext.Name) {
					contextPath, have, isInstalled = cp, p, true
				}
			}
		}
		listed[contextPath] = true

		if !ext.IsInstalled() {
			if !isInstalled {
				s.record(SectionApplications, item(ext), ActionUnchanged, "not installed", nil)
				continue
			}
			remove = append(remove, contextPath)
			pending = append(pending, pendingExtension{item(ext), "removed version " + have.Version})
			continue
		}

		version := resolveExtensionVersion(*plugin, ext.VersionOrLatest())
		if version == "" {
			s.record(SectionApplications, item(ext), ActionFailed, "",
				fmt.Errorf("extension %q has no version or tag %q", ext.Name, ext.VersionOrLatest()))
			continue
		}
		modules, err := s.extensionModules(ctx, plugin.ContextPath(), version)
		if err != nil {
			s.record(SectionApplications, item(ext), ActionFailed, "", err)
			continue
		}
		installedModules := slices.Sorted(slices.Values(have.Modules))
		modulesMatch := slices.Equal(modules, installedModules)
		if isInstalled && have.Version == version && modulesMatch {
			s.record(SectionApplications, item(ext), ActionUnchanged, "version "+version+" installed", nil)
			continue
		}
		// The remotes entry is written as the Administration application does;
		// an installed version is replaced
		if isInstalled {
			remove = append(remove, contextPath)
		}
		install[contextPath+"@"+version] = modules
		detail := "installed version " + version
		switch {
		case isInstalled && have.Version != version:
			detail = fmt.Sprintf("version %s -> %s", have.Version, version)
		case isInstalled:
			detail = fmt.Sprintf("version %s: modules updated (%s)", version, strings.Join(modules, ", "))
		}
		pending = append(pending, pendingExtension{item(ext), detail})
	}
	if spec.Extensions.Exact() {
		var unlisted []string
		for _, contextPath := range slices.Sorted(maps.Keys(installed)) {
			if !listed[contextPath] {
				unlisted = append(unlisted, contextPath)
			}
		}
		switch {
		case len(unlisted) == 0:
		case unresolved:
			// Never remove an extension which may be the one that failed
			s.record(SectionApplications, unlistedItem, ActionSkipped,
				"mode exact: the installed extensions which are not listed are kept because a listed extension could not be resolved: "+strings.Join(unlisted, ", "), nil)
		default:
			for _, contextPath := range unlisted {
				remove = append(remove, contextPath)
				pending = append(pending, pendingExtension{spec.Name + "/" + contextPath, "removed version " + installed[contextPath].Version + " (not listed, mode exact)"})
			}
		}
	}
	if len(pending) == 0 {
		return
	}

	result := s.Client.UIApplicationPlugins.Update(ctx, own.ID(), applicationplugins.UpdateOptions{
		Remove: remove,
		Body:   map[string]any{"config": map[string]any{"remotes": install}},
	})
	for _, change := range pending {
		if result.Err != nil {
			s.record(SectionApplications, change.item, ActionFailed, strings.Replace(change.detail, "installed", "install", 1), result.Err)
			continue
		}
		s.record(SectionApplications, change.item, ActionUpdated, change.detail, nil)
	}
}
