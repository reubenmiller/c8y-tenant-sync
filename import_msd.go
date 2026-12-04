package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// The microservice-deployer (MSD) variables which import msd reads
const (
	msdResourceBaseURL     = "RESOURCE_BASE_URL"
	msdResourceUser        = "RESOURCE_USER"
	msdResourcePassword    = "RESOURCE_PASSWORD"
	msdMicroserviceURLs    = "MICROSERVICE_URLS_STRING"
	msdAppURLs             = "APP_URLS_STRING"
	msdPluginURLs          = "UI_PLUGINS_URLS_STRING"
	msdPluginAvailability  = "UI_PLUGINS_AVAILABILITY"
	msdPluginInstalls      = "UI_PLUGINS_INSTALLS"
	msdPluginTags          = "UI_PLUGINS_TAGS"
	msdPluginRollingTags   = "UI_PLUGINS_ROLLING_TAGS"
	msdPluginNoWebSdkTag   = "UI_PLUGINS_NO_WEBSDK_STABLE_TAG"
	msdManifestOverrides   = "MANIFEST_OVERRIDES"
	msdSkipSubscription    = "SKIP_SUBSCRIPTION"
	msdResourceSourceName  = "resources"
	msdLocalFSPrefix       = "file:///localfs/"
	msdGitHubLatestRelease = "releases/latest"
)

// msdNotImported are MSD variables which have no field in the manifest,
// with what replaces them
var msdNotImported = []struct {
	name string
	hint string
}{
	{"RETRY_NUMBER", "use --retries or requests.retries"},
	{"C8Y_SETTINGS_DEFAULTS_TIMEOUT", "use --timeout or requests.timeout"},
	{"WAITING_TIME", "use --wait or microservices[].wait to wait until uploaded microservices are ready"},
	{"FORCE_UPLOAD", "use --replace for a single run"},
	{"UI_PLUGINS_REALIGN_TAGS", "extension tags are always kept in sync"},
	{"FORCE_UI_TAG_REALIGNMENT", "extension tags are always kept in sync"},
	{"MICROSERVICE_APPKEY_MAPPING", "deprecated: set key on the microservices instead"},
	{"APP_APPKEY_MAPPING", "deprecated: set key on the applications instead"},
	{"UI_PLUGINS_OLD_MODE", "the deprecated 5.x delivery is not supported"},
	{"APPLICATIONS_OLD_MODE", "the deprecated 5.x delivery is not supported"},
}

// MSDVariables are the variables which import msd reads from the
// environment when no env file is given
var MSDVariables = func() []string {
	names := []string{
		msdResourceBaseURL, msdResourceUser, msdResourcePassword,
		msdMicroserviceURLs, msdAppURLs, msdPluginURLs,
		msdPluginAvailability, msdPluginInstalls, msdPluginTags, msdPluginRollingTags, msdPluginNoWebSdkTag,
		msdManifestOverrides, msdSkipSubscription,
	}
	for _, item := range msdNotImported {
		names = append(names, item.name)
	}
	return names
}()

// msdImport converts a microservice-deployer configuration into a manifest
type msdImport struct {
	vars     map[string]string
	manifest *Manifest
	warnings []string
	// usesResources reports whether an entry downloads from the named
	// source of RESOURCE_BASE_URL
	usesResources bool
	localFiles    bool
}

// ImportMSD converts the variables of a microservice-deployer configuration
// into a manifest. The warnings name what needs a review because it has no
// exact equivalent.
func ImportMSD(vars map[string]string) (*Manifest, []string, error) {
	imp := &msdImport{vars: vars, manifest: &Manifest{}}
	if err := imp.run(); err != nil {
		return nil, nil, err
	}
	return imp.manifest, imp.warnings, nil
}

func (imp *msdImport) get(name string) string {
	return strings.TrimSpace(imp.vars[name])
}

func (imp *msdImport) warnf(format string, args ...any) {
	imp.warnings = append(imp.warnings, fmt.Sprintf(format, args...))
}

func (imp *msdImport) run() error {
	m := imp.manifest

	for _, url := range splitMSDList(imp.get(msdMicroserviceURLs)) {
		source, name, err := imp.source(msdMicroserviceURLs, url, true)
		if err != nil {
			return err
		}
		m.Microservices = append(m.Microservices, MicroserviceSpec{Name: name, Source: source})
	}
	for _, url := range splitMSDList(imp.get(msdAppURLs)) {
		source, name, err := imp.source(msdAppURLs, url, true)
		if err != nil {
			return err
		}
		m.Applications = append(m.Applications, ApplicationSpec{Name: name, Source: source})
	}
	if err := imp.extensions(); err != nil {
		return err
	}
	if err := imp.installs(); err != nil {
		return err
	}
	if err := imp.overrides(); err != nil {
		return err
	}
	if err := imp.checkNames(); err != nil {
		return err
	}

	if imp.usesResources {
		server := &HTTPServerSpec{BaseURL: strings.TrimSuffix(imp.get(msdResourceBaseURL), "/") + "/"}
		if imp.get(msdResourceUser) != "" {
			// The credentials stay in the environment: the manifest only
			// refers to the variables of the MSD configuration
			server.Username = "${" + msdResourceUser + "}"
			if imp.vars[msdResourcePassword] != "" {
				server.PasswordFrom = &SecretRef{Env: msdResourcePassword}
			}
		}
		m.Sources = map[string]NamedSourceSpec{msdResourceSourceName: {HTTP: server}}
	}
	if imp.localFiles {
		imp.warnf("local files (%s) are read relative to the directory of the manifest: put them there or change the paths", msdLocalFSPrefix)
	}

	if strings.EqualFold(imp.get(msdSkipSubscription), "true") && len(m.Microservices) > 0 {
		imp.warnf("%s=true has no equivalent: every microservice with a source is subscribed to the target tenant", msdSkipSubscription)
	}
	for _, item := range msdNotImported {
		if imp.get(item.name) != "" {
			imp.warnf("%s is not imported: %s", item.name, item.hint)
		}
	}
	return nil
}

// splitMSDList splits a comma-separated list, as MSD does for its URL lists
func splitMSDList(value string) []string {
	var items []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// msdVersionPattern matches a version on its own, e.g. a folder named after
// the release (10.17.0.0.40) or a release tag (v1.4.0)
var msdVersionPattern = regexp.MustCompile(`^v?\d+(\.\d+)+(-[0-9A-Za-z.]+)?$`)

// source converts an entry of an MSD URL list into a source and the name
// MSD derives from its filename. MSD joins every entry to RESOURCE_BASE_URL.
func (imp *msdImport) source(variable, entry string, needsVersion bool) (*Source, string, error) {
	base := strings.Trim(imp.get(msdResourceBaseURL), "/")
	relative := strings.Trim(entry, "/")
	if base == "" {
		return nil, "", fmt.Errorf("%s: %s is required to resolve %q", variable, msdResourceBaseURL, entry)
	}
	full := base + "/" + relative
	filename := path.Base(full)
	name := msdEntityName(filename)
	lower := strings.ToLower(full)

	switch {
	case strings.HasPrefix(lower, "file:"):
		if !strings.HasPrefix(full, msdLocalFSPrefix) || strings.Contains(full, "/../") {
			return nil, "", fmt.Errorf("%s: %q: local files must be in the form %s... without /../", variable, full, msdLocalFSPrefix)
		}
		imp.localFiles = true
		if needsVersion && archiveVersionPattern.FindStringSubmatch(filename) == nil {
			imp.warnf("%s: %s has no version in its filename: an existing binary is only replaced with --replace", variable, full)
		}
		return &Source{Path: strings.TrimPrefix(full, msdLocalFSPrefix)}, name, nil

	case strings.Contains(lower, "api.github.com/repos/") && strings.HasSuffix(lower, "/"+msdGitHubLatestRelease):
		// MSD downloads the first asset of the latest release
		repo := full[strings.Index(lower, "api.github.com/repos/")+len("api.github.com/repos/") : len(full)-len("/"+msdGitHubLatestRelease)]
		owner, repoName, ok := strings.Cut(repo, "/")
		if !ok || owner == "" || repoName == "" || strings.Contains(repoName, "/") {
			return nil, "", fmt.Errorf("%s: %q is not a GitHub latest release URL (https://api.github.com/repos/<owner>/<repo>/releases/latest)", variable, full)
		}
		imp.warnf("%s: %q is named after the repository %s: check that it matches the name of the asset", variable, repoName, repo)
		return &Source{GitHub: &GitHubSource{Repo: repo, Assets: []string{"*.zip"}}}, repoName, nil

	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		imp.usesResources = true
		source := &HTTPSource{From: msdResourceSourceName, Path: relative}
		if needsVersion && archiveVersionPattern.FindStringSubmatch(filename) == nil {
			// MSD reads the version from the cumulocity.json of the zip.
			// Releases are often kept in a folder named after the version.
			folders := strings.Split(path.Dir(relative), "/")
			for i := len(folders) - 1; i >= 0; i-- {
				if msdVersionPattern.MatchString(folders[i]) {
					source.Version = strings.TrimPrefix(folders[i], "v")
					break
				}
			}
			if source.Version != "" {
				imp.warnf("%s: the version of %s is taken from its folder (%s)", variable, relative, source.Version)
			} else {
				imp.warnf("%s: %s has no version in its path: set http.version, otherwise an existing binary is only replaced with --replace", variable, relative)
			}
		}
		return &Source{HTTP: source}, name, nil

	default:
		return nil, "", fmt.Errorf("%s: %q: only http(s) URLs and %s files are supported", variable, full, msdLocalFSPrefix)
	}
}

var (
	msdDuplicateSuffix = regexp.MustCompile(`\s+\(\d+\)$`)
	msdVersionSuffix   = regexp.MustCompile(`[_-]v?\d+(\.\d+)+(-SNAPSHOT)?$`)
)

// msdEntityName is the name MSD (and go-c8y-cli) gives an application
// uploaded from a file: the filename without its extension, an OS duplicate
// suffix such as " (1)" and a version suffix, e.g. svc-1.2.0.zip is svc
func msdEntityName(filename string) string {
	name := filename
	if i := strings.LastIndex(name, "."); i > 0 {
		name = name[:i]
	}
	name = msdDuplicateSuffix.ReplaceAllString(name, "")
	return msdVersionSuffix.ReplaceAllString(name, "")
}

// parseMSDPairs parses "<name>:a,b;<name2>:c" (UI_PLUGINS_TAGS,
// UI_PLUGINS_ROLLING_TAGS and UI_PLUGINS_INSTALLS) in the order written
func parseMSDPairs(variable, value string) ([]string, map[string][]string, error) {
	var names []string
	pairs := map[string][]string{}
	for _, pair := range strings.Split(value, ";") {
		if strings.TrimSpace(pair) == "" {
			continue
		}
		name, list, ok := strings.Cut(pair, ":")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, nil, fmt.Errorf("%s: %q must be <name>:<item>,<item>", variable, strings.TrimSpace(pair))
		}
		if _, dup := pairs[name]; dup {
			return nil, nil, fmt.Errorf("%s: %q is listed twice", variable, name)
		}
		items := []string{}
		for _, item := range splitMSDList(list) {
			if slices.Contains(items, item) {
				return nil, nil, fmt.Errorf("%s: %q is listed twice for %q", variable, item, name)
			}
			items = append(items, item)
		}
		names = append(names, name)
		pairs[name] = items
	}
	return names, pairs, nil
}

// extensions converts the UI plugins with their tags and availability
func (imp *msdImport) extensions() error {
	urls := splitMSDList(imp.get(msdPluginURLs))
	tagNames, tags, err := parseMSDPairs(msdPluginTags, imp.get(msdPluginTags))
	if err != nil {
		return err
	}
	rollingNames, rolling, err := parseMSDPairs(msdPluginRollingTags, imp.get(msdPluginRollingTags))
	if err != nil {
		return err
	}
	availability := strings.ToUpper(imp.get(msdPluginAvailability))
	switch availability {
	case "", ExtensionAvailabilityPrivate, ExtensionAvailabilityShared, ExtensionAvailabilityMarket:
	default:
		return fmt.Errorf("%s must be %s, %s or %s, got %q", msdPluginAvailability, ExtensionAvailabilityPrivate, ExtensionAvailabilityShared, ExtensionAvailabilityMarket, imp.get(msdPluginAvailability))
	}
	webSdkTag := !strings.EqualFold(imp.get(msdPluginNoWebSdkTag), "true")

	for _, url := range urls {
		source, name, err := imp.source(msdPluginURLs, url, false)
		if err != nil {
			return err
		}
		ext := ExtensionSpec{Name: name, Source: *source, Availability: availability, WebSdkStableTag: webSdkTag}
		fixed, hasFixed := lookupName(tags, name)
		if !hasFixed {
			// MSD tags a plugin with latest unless UI_PLUGINS_TAGS names it
			fixed = []string{"latest"}
		}
		combined := slices.Clone(fixed)
		moving, _ := lookupName(rolling, name)
		for _, tag := range moving {
			if !slices.Contains(combined, tag) {
				combined = append(combined, tag)
			}
		}
		if !slices.Equal(combined, []string{"latest"}) {
			ext.Tags = combined
		}
		imp.manifest.Extensions = append(imp.manifest.Extensions, ext)
	}
	if len(urls) > 0 {
		imp.warnf("%s: the extension names are taken from the filenames: check that they match the names in their cumulocity.json", msdPluginURLs)
	}

	for _, item := range []struct {
		variable string
		names    []string
	}{{msdPluginTags, tagNames}, {msdPluginRollingTags, rollingNames}} {
		for _, name := range item.names {
			if imp.extension(name) == nil {
				imp.warnf("%s: %q is not one of the imported extensions (%s), so its tags are not imported", item.variable, name, msdPluginURLs)
			}
		}
	}
	return nil
}

// lookupName returns the value of the name, ignoring case
func lookupName(values map[string][]string, name string) ([]string, bool) {
	for key, value := range values {
		if sameName(key, name) {
			return value, true
		}
	}
	return nil, false
}

func (imp *msdImport) extension(name string) *ExtensionSpec {
	for i := range imp.manifest.Extensions {
		if sameName(imp.manifest.Extensions[i].Name, name) {
			return &imp.manifest.Extensions[i]
		}
	}
	return nil
}

func (imp *msdImport) application(name string) *ApplicationSpec {
	for i := range imp.manifest.Applications {
		if imp.manifest.Applications[i].Name == name {
			return &imp.manifest.Applications[i]
		}
	}
	return nil
}

func (imp *msdImport) microservice(name string) int {
	for i := range imp.manifest.Microservices {
		if imp.manifest.Microservices[i].Name == name {
			return i
		}
	}
	return -1
}

// installs converts UI_PLUGINS_INSTALLS into the extensions of web
// applications
func (imp *msdImport) installs() error {
	plugins, apps, err := parseMSDPairs(msdPluginInstalls, imp.get(msdPluginInstalls))
	if err != nil {
		return err
	}
	for _, plugin := range plugins {
		if imp.extension(plugin) == nil {
			imp.warnf("%s: %q is not one of the imported extensions (%s): it must already be on the tenant", msdPluginInstalls, plugin, msdPluginURLs)
		}
		for _, appName := range apps[plugin] {
			app := imp.application(appName)
			if app == nil {
				imp.manifest.Applications = append(imp.manifest.Applications, ApplicationSpec{Name: appName})
				app = &imp.manifest.Applications[len(imp.manifest.Applications)-1]
				imp.warnf("%s: %q gets extensions but has no source: extensions are only installed into a web application owned by the tenant running the sync", msdPluginInstalls, appName)
			}
			app.Extensions.Items = append(app.Extensions.Items, ApplicationExtensionSpec{Name: plugin})
		}
	}
	return nil
}

// msdOverride is an entry (or an item of a list entry) of MANIFEST_OVERRIDES
type msdOverride struct {
	Name                     string `yaml:"name"`
	Key                      string `yaml:"key"`
	ContextPath              string `yaml:"contextPath"`
	MicroserviceManifestSpec `yaml:",inline"`
}

// overrides applies MANIFEST_OVERRIDES: the manifest overrides, names, keys
// and context paths of the microservices and web applications, keyed by the
// name MSD delivers them under
func (imp *msdImport) overrides() error {
	raw := imp.get(msdManifestOverrides)
	if raw == "" || raw == "{}" {
		return nil
	}
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &root); err != nil {
		return fmt.Errorf("%s: %w", msdManifestOverrides, err)
	}
	if len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%s must be a JSON object keyed by the delivered names", msdManifestOverrides)
	}
	mapping := root.Content[0]
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		name, value := mapping.Content[i].Value, mapping.Content[i+1]
		var items []msdOverride
		list := value.Kind == yaml.SequenceNode
		nodes := []*yaml.Node{value}
		if list {
			if len(value.Content) == 0 {
				return fmt.Errorf("%s: %q: a list must not be empty", msdManifestOverrides, name)
			}
			nodes = value.Content
		}
		for _, node := range nodes {
			if node.Kind != yaml.MappingNode {
				return fmt.Errorf("%s: %q must be an object or a list of objects", msdManifestOverrides, name)
			}
			var item msdOverride
			decoder := yaml.NewDecoder(bytes.NewReader([]byte(nodeYAML(node))))
			decoder.KnownFields(true)
			if err := decoder.Decode(&item); err != nil {
				return fmt.Errorf("%s: %q: %w", msdManifestOverrides, name, err)
			}
			items = append(items, item)
		}

		switch {
		case imp.microservice(name) >= 0:
			if err := imp.overrideMicroservice(name, items, list); err != nil {
				return err
			}
		case imp.application(name) != nil:
			imp.overrideApplication(name, items, list)
		case imp.extension(name) != nil:
			imp.warnf("%s: %q is an extension, which can't be overridden", msdManifestOverrides, name)
		default:
			imp.warnf("%s: %q is not one of the imported microservices or web applications, so its entry is not imported", msdManifestOverrides, name)
		}
	}
	return nil
}

// overrideMicroservice applies an entry to a microservice. A list entry
// delivers the zip once per item: the items become variants with the same
// source.
func (imp *msdImport) overrideMicroservice(name string, items []msdOverride, list bool) error {
	index := imp.microservice(name)
	base := imp.manifest.Microservices[index]
	variants := make([]MicroserviceSpec, 0, len(items))
	for _, item := range items {
		ms := base
		if item.Name != "" && item.Name != name {
			ms.Name = item.Name
			if list {
				// MSD's variants share one context path and are not
				// subscribed; every subscribed variant needs its own
				ms.ContextPath = item.Name
			}
			if item.Key == "" {
				// MSD's key for a renamed microservice
				ms.Key = item.Name + "-key"
			}
		}
		if item.Key != "" {
			ms.Key = item.Key
		}
		if item.ContextPath != "" {
			imp.warnf("%s: %q: contextPath can't be overridden for a microservice", msdManifestOverrides, name)
		}
		if !reflect.ValueOf(item.MicroserviceManifestSpec).IsZero() {
			spec := item.MicroserviceManifestSpec
			ms.Manifest = &spec
		}
		for _, other := range variants {
			if other.Name == ms.Name {
				return fmt.Errorf("%s: %q: the items of a list need their own name, %q is used twice", msdManifestOverrides, name, ms.Name)
			}
		}
		variants = append(variants, ms)
	}
	if list {
		imp.warnf("%s: the variants of %q are subscribed, so each renamed variant gets its own context path", msdManifestOverrides, name)
	}
	imp.manifest.Microservices = slices.Replace(imp.manifest.Microservices, index, index+1, variants...)
	return nil
}

// overrideApplication applies an entry to a web application: only name,
// key, contextPath and description apply to web applications
func (imp *msdImport) overrideApplication(name string, items []msdOverride, list bool) {
	index := slices.IndexFunc(imp.manifest.Applications, func(a ApplicationSpec) bool { return a.Name == name })
	base := imp.manifest.Applications[index]
	apps := make([]ApplicationSpec, 0, len(items))
	for _, item := range items {
		app := base
		if item.Name != "" && item.Name != name {
			app.Name = item.Name
			if !list {
				// A new name alone renames the web application in place
				app.RenamedFrom = []string{name}
			}
		}
		if item.ContextPath != "" {
			app.ContextPath = item.ContextPath
			if item.Key == "" {
				// MSD's key for a moved web application
				app.Key = item.ContextPath + "-key"
			}
		}
		if item.Key != "" {
			app.Key = item.Key
		}
		app.Description = item.Description
		rest := item.MicroserviceManifestSpec
		rest.Description = ""
		if !reflect.ValueOf(rest).IsZero() {
			imp.warnf("%s: %q: only name, key, contextPath and description apply to a web application, the other fields are not imported", msdManifestOverrides, name)
		}
		apps = append(apps, app)
	}
	imp.manifest.Applications = slices.Replace(imp.manifest.Applications, index, index+1, apps...)
}

// checkNames rejects two entries of one section with the same name, which
// MSD rejects too
func (imp *msdImport) checkNames() error {
	check := func(section string, names []string) error {
		seen := map[string]bool{}
		for _, name := range names {
			key := strings.ToLower(name)
			if seen[key] {
				return fmt.Errorf("%s: %q is delivered twice", section, name)
			}
			seen[key] = true
		}
		return nil
	}
	var names []string
	for _, ms := range imp.manifest.Microservices {
		names = append(names, ms.Name)
	}
	if err := check(SectionMicroservices, names); err != nil {
		return err
	}
	names = nil
	for _, app := range imp.manifest.Applications {
		names = append(names, app.Name)
	}
	if err := check(SectionApplications, names); err != nil {
		return err
	}
	names = nil
	for _, ext := range imp.manifest.Extensions {
		names = append(names, ext.Name)
	}
	return check(SectionExtensions, names)
}

// ParseEnvFile reads KEY=VALUE lines as docker run --env-file does: blank
// lines and lines starting with # are skipped, and a line with only a name
// takes the value from the environment. An optional "export " prefix and
// quotes around the value are removed.
func ParseEnvFile(data []byte) (map[string]string, error) {
	vars := map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		text = strings.TrimPrefix(text, "export ")
		name, value, ok := strings.Cut(text, "=")
		name = strings.TrimSpace(name)
		if !envNamePattern.MatchString(name) {
			return nil, fmt.Errorf("line %d: %q is not a variable name", line, name)
		}
		if !ok {
			if env, set := os.LookupEnv(name); set {
				vars[name] = env
			}
			continue
		}
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		vars[name] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return vars, nil
}

// msdVariablesFromEnv returns the MSD variables which are set in the
// environment
func msdVariablesFromEnv() map[string]string {
	vars := map[string]string{}
	for _, name := range MSDVariables {
		if value, ok := os.LookupEnv(name); ok {
			vars[name] = value
		}
	}
	return vars
}
