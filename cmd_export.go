package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/applications"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/retentionrules"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/currenttenant"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/tenantoptions"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/trustedcertificates/certificateauthority"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/usergroups"
	inventoryroles "github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/userroles/inventory"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// ExportSections are the manifest sections which export can read from a tenant
var ExportSections = []string{
	SectionTenantOptions,
	SectionAlarmMapping,
	SectionFeatures,
	SectionRetentionRules,
	SectionCertificateAuthority,
	SectionMicroservices,
	SectionApplications,
	SectionDeviceGroups,
	SectionSmartGroups,
	SectionGlobalRoles,
	SectionInventoryRoles,
	SectionUsers,
	SectionLoginOptions,
	SectionDashboards,
	SectionSoftware,
	SectionFirmware,
	SectionConfiguration,
	SectionDigitalTwin,
	SectionSmartFunctions,
	SectionDeploymentManager,
}

// defaultExportSections are the sections exported without --only: all
// sections except the opt-in ones
func defaultExportSections() []string {
	var sections []string
	for _, section := range ExportSections {
		if !slices.Contains(optInExportSections, section) {
			sections = append(sections, section)
		}
	}
	return sections
}

// exportOptions holds the flags of the export command
type exportOptions struct {
	output      string
	only        []string
	allFeatures bool
	// configurationContent writes uploaded configuration files inline
	configurationContent bool
	// dashboardFiles is the directory for the files of dashboard widgets
	dashboardFiles string
	force          bool
	verbose        bool
	debug          bool
}

func newExportCmd() *cobra.Command {
	opts := &exportOptions{}
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Create a manifest from the current state of a tenant",
		Long: `Read the tenant of the active go-c8y-cli session and write a manifest which describes it.

Exported sections: ` + strings.Join(defaultExportSections(), ", ") + `.
The users and dashboards sections are opt-in: they are only exported when they are named in --only.

- tenantOptions: all options except credentials (credentials.* keys are never exported)
  and the alarm mapping (exported in the alarmMapping section)
- alarmMapping: the alarm types mapped to a severity and text, sorted by alarm type
- features: feature toggles set for the tenant (use --all-features for all toggles)
- retentionRules: all retention rules
- certificateAuthority: the state of the Cumulocity CA, if the tenant has one
- microservices: microservices the tenant is subscribed to but does not own (such as the
  built-in microservices)
- applications: web applications the tenant is subscribed to but does not own (such as the
  built-in Cockpit and Device Management applications)
- deviceGroups: the tree of device groups with name and description (other fragments
  and the devices in the groups are not exported)
- smartGroups: the smart groups with name, description, query and their table settings (only
  those which differ from the UI default); the hidden helper groups the UI creates are not exported
- globalRoles: all global roles (the built-in ones too) with their description and permissions
- inventoryRoles: all inventory roles with their permissions (users' inventory roles are
  exported in the users section)
- users (opt-in, only with --only users): the users with userName, email, firstName,
  lastName, enabled (only when false), their global roles and their inventory roles by
  device group. Each user gets ifMissing: skip, so applying the export never creates
  accounts. Passwords and other personal fields are never exported. Microservice service
  users (service_*) and device users are left out. The output contains personal data
- loginOptions: the preferred login mode, the basic restrictions, the OAI-Secure session
  and the SSO login option (its client secret is never exported: it is replaced by a
  clientSecretFrom reference to the SSO_CLIENT_SECRET environment variable)
- dashboards (opt-in and experimental, only with --only dashboards): the device type dashboards
  with their settings and widgets. The manifest has no IDs of the tenant: global roles and
  data point library entries are exported by name. Uploaded images and Markdown files are only
  exported with --dashboard-files, and their widgets are left out otherwise. Other dashboards
  (of a single device or group) and reports are not exported
- software, firmware: the versions which link to an external url or have no url, one entry
  per version. Versions with a file uploaded to Cumulocity are not exported, since the file
  would be missing in the manifest: add them with a source
- configuration: the configuration items which link to an external url or have no url. The
  text of uploaded files is only exported with --configuration-content (it can contain secrets)
- digitalTwin: the tenant's own property and asset definitions (library definitions and
  definitions shared from the enterprise tenant are not exported)
- smartFunctions: the deployed Data Preparation rules as inline rules with their code and
  tests (drafts and the AI chat history are not exported)
- deploymentManager (private preview): the deployments with their settings, active version
  and versions (drafts included); the gate progress (opened steps, approvals) is left out of
  the gate configuration. Skipped when the tenant has no Deployment Manager

What a section leaves out is listed on stderr.

Review the manifest before applying it to other tenants.`,
		Example: formatExamples(
			example{"export", "Print a manifest of the current tenant"},
			example{"export --output-file tenant.yaml", "Write the manifest of the current tenant to a file"},
			example{"export --only tenantOptions,features", "Export only the tenant options and feature toggles"},
			example{"export --only microservices,applications", "Export only the subscribed microservices and web applications"},
			example{"export --only software,firmware", "Export only the software and firmware versions which link to an external url"},
			example{"export --only configuration --configuration-content", "Export the configuration repository with the text of uploaded files"},
			example{"export --only dashboards --dashboard-files dashboards --output-file dashboards.yaml", "Export the device type dashboards with their images (opt-in, experimental)"},
			example{"export --only users", "Export only the users with their global and inventory roles (opt-in)"},
		),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runExport(cmd.Context(), opts, cmd.OutOrStdout())
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&opts.output, "output-file", "", "Write the manifest to a file instead of stdout")
	flags.StringSliceVar(&opts.only, "only", nil, "Comma-separated list of sections to export (default: all except the opt-in ones, users and dashboards). Sections: "+strings.Join(ExportSections, ", "))
	flags.BoolVar(&opts.allFeatures, "all-features", false, "Export all feature toggles, not only the ones set for the tenant")
	flags.BoolVar(&opts.configurationContent, "configuration-content", false, "Download uploaded configuration files and write their text into the manifest (it can contain secrets)")
	flags.StringVar(&opts.dashboardFiles, "dashboard-files", "", "Directory to write the uploaded images and Markdown files of dashboard widgets to (experimental)")
	flags.BoolVar(&opts.force, "force", false, "Overwrite the --output-file file, and files in --dashboard-files, if they already exist")
	flags.BoolVar(&opts.verbose, "verbose", false, "Enable detailed logging")
	flags.BoolVar(&opts.debug, "debug", false, "Enable debug mode (verbose logging + HTTP debug)")

	_ = cmd.RegisterFlagCompletionFunc("only", cobra.FixedCompletions(ExportSections, cobra.ShellCompDirectiveNoFileComp))
	_ = cmd.RegisterFlagCompletionFunc("output-file", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return []string{"yaml", "yml"}, cobra.ShellCompDirectiveFilterFileExt
	})
	return cmd
}

func runExport(ctx context.Context, opts *exportOptions, stdout io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	configureLogging(opts.verbose, opts.debug)

	for _, section := range opts.only {
		if !isExportSection(section) {
			return fmt.Errorf("unknown section %q. Valid sections: %s", strings.TrimSpace(section), strings.Join(ExportSections, ", "))
		}
	}
	if opts.output != "" && !opts.force {
		if _, err := os.Stat(opts.output); err == nil {
			return fmt.Errorf("%s already exists (use --force to overwrite)", opts.output)
		}
	}

	client, err := RuntimeFromEnv().NewClient(opts.debug)
	if err != nil {
		return err
	}

	exporter := &Exporter{
		Client:      client,
		Sections:    opts.only,
		AllFeatures: opts.allFeatures,

		ConfigurationContent: opts.configurationContent,
		DashboardFiles:       opts.dashboardFiles,
		ManifestDir:          filepath.Dir(opts.output),
		Force:                opts.force,
	}
	manifest, tenantID, err := exporter.Export(ctx)
	if err != nil {
		return err
	}

	content, err := MarshalManifest(manifest, fmt.Sprintf("Exported from tenant %s (%s) on %s",
		tenantID, client.BaseURL().Host, time.Now().UTC().Format(time.RFC3339)))
	if err != nil {
		return err
	}

	if opts.output == "" {
		_, err := stdout.Write(content)
		return err
	}
	if err := os.WriteFile(opts.output, content, 0o644); err != nil {
		return fmt.Errorf("failed to write manifest: %w", err)
	}
	fmt.Fprintf(os.Stderr, "✓ Wrote %s\n", opts.output)
	return nil
}

func isExportSection(name string) bool {
	for _, section := range ExportSections {
		if strings.EqualFold(strings.TrimSpace(name), section) {
			return true
		}
	}
	return false
}

// Exporter reads the state of a tenant into a manifest
type Exporter struct {
	Client *api.Client
	// Sections to export (all ExportSections except the opt-in ones when
	// empty)
	Sections []string
	// AllFeatures exports all feature toggles instead of only the ones set
	// for the tenant
	AllFeatures bool
	// ConfigurationContent exports the text of uploaded configuration files
	// as inline content
	ConfigurationContent bool
	// DashboardFiles is the directory the uploaded files of dashboard widgets
	// are written to (empty: the widgets are left out). The manifest refers
	// to them relative to ManifestDir.
	DashboardFiles string
	ManifestDir    string
	// Force overwrites existing files in DashboardFiles
	Force bool

	// tenantHosts are the hosts which binaries of the tenant are linked with
	tenantHosts []string

	// groups are the device groups of the tenant, listed once per export
	groups []deviceGroupNode
}

// enabled reports whether a section is exported: all sections except the
// opt-in ones when no sections are selected
func (e *Exporter) enabled(section string) bool {
	if len(e.Sections) == 0 {
		return !slices.Contains(optInExportSections, section)
	}
	for _, name := range e.Sections {
		if strings.EqualFold(strings.TrimSpace(name), section) {
			return true
		}
	}
	return false
}

// Export reads the selected sections of the current tenant and returns the
// manifest and the tenant ID
func (e *Exporter) Export(ctx context.Context) (*Manifest, string, error) {
	tenant := e.Client.Tenants.Current.Get(ctx, currenttenant.GetOptions{})
	if tenant.Err != nil {
		return nil, "", fmt.Errorf("failed to get current tenant: %w", tenant.Err)
	}
	tenantID := tenant.Data.Name()
	e.tenantHosts = []string{e.Client.BaseURL().Host, tenant.Data.DomainName()}
	if _, parent, ok := strings.Cut(tenant.Data.DomainName(), "."); ok {
		// Binaries are linked with the tenant ID, e.g. t123.example.com
		e.tenantHosts = append(e.tenantHosts, tenantID+"."+parent)
	}

	manifest := &Manifest{}
	steps := []struct {
		section string
		run     func() error
	}{
		{SectionTenantOptions, func() (err error) { manifest.TenantOptions, err = e.tenantOptions(ctx); return }},
		{SectionAlarmMapping, func() (err error) { manifest.AlarmMapping, err = e.alarmMapping(ctx); return }},
		{SectionFeatures, func() (err error) { manifest.Features, err = e.features(ctx); return }},
		{SectionRetentionRules, func() (err error) { manifest.RetentionRules, err = e.retentionRules(ctx); return }},
		{SectionCertificateAuthority, func() (err error) { manifest.CertificateAuthority, err = e.certificateAuthority(ctx); return }},
		{SectionMicroservices, func() (err error) { manifest.Microservices, err = e.microservices(ctx, tenantID); return }},
		{SectionApplications, func() (err error) { manifest.Applications, err = e.applications(ctx, tenantID); return }},
		{SectionDeviceGroups, func() (err error) {
			groups, err := e.deviceGroupNodes(ctx)
			manifest.DeviceGroups = deviceGroupTree(groups)
			return
		}},
		{SectionSmartGroups, func() (err error) { manifest.SmartGroups, err = listSmartGroups(ctx, e.Client); return }},
		{SectionGlobalRoles, func() (err error) { manifest.GlobalRoles, err = e.globalRoles(ctx); return }},
		{SectionInventoryRoles, func() (err error) { manifest.InventoryRoles, err = e.inventoryRoles(ctx); return }},
		{SectionUsers, func() (err error) { manifest.Users, err = e.users(ctx); return }},
		{SectionLoginOptions, func() (err error) { manifest.LoginOptions, err = e.loginOptions(ctx); return }},
		{SectionDashboards, func() (err error) { manifest.Dashboards, err = e.dashboards(ctx); return }},
		{SectionSoftware, func() (err error) { manifest.Software, err = e.software(ctx); return }},
		{SectionFirmware, func() (err error) { manifest.Firmware, err = e.firmware(ctx); return }},
		{SectionConfiguration, func() (err error) { manifest.Configuration, err = e.configuration(ctx); return }},
		{SectionDigitalTwin, func() (err error) { manifest.DigitalTwin, err = e.digitalTwin(ctx); return }},
		{SectionSmartFunctions, func() (err error) { manifest.SmartFunctions, err = e.smartFunctions(ctx); return }},
		{SectionDeploymentManager, func() (err error) { manifest.DeploymentManager, err = exportDeploymentManager(ctx, e.Client); return }},
	}
	for _, step := range steps {
		if !e.enabled(step.section) {
			continue
		}
		if err := step.run(); err != nil {
			return nil, tenantID, fmt.Errorf("failed to export %s: %w", step.section, err)
		}
	}
	return manifest, tenantID, nil
}

func (e *Exporter) tenantOptions(ctx context.Context) ([]TenantOptionSpec, error) {
	var specs []TenantOptionSpec
	result := e.Client.Tenants.Options.List(ctx, tenantoptions.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
	})
	for option, err := range result.Items() {
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(option.Key(), "credentials.") {
			continue
		}
		if option.Category() == AlarmMappingCategory {
			// Exported in the alarmMapping section
			continue
		}
		specs = append(specs, TenantOptionSpec{Category: option.Category(), Key: option.Key(), Value: option.Value()})
	}
	sort.SliceStable(specs, func(i, j int) bool {
		if specs[i].Category != specs[j].Category {
			return specs[i].Category < specs[j].Category
		}
		return specs[i].Key < specs[j].Key
	})
	return specs, nil
}

func (e *Exporter) features(ctx context.Context) ([]FeatureSpec, error) {
	var specs []FeatureSpec
	result := e.Client.Features.List(ctx)
	for feature, err := range result.Items() {
		if err != nil {
			return nil, err
		}
		// Strategy TENANT means the toggle is set for the tenant; other
		// toggles follow the platform default
		if !e.AllFeatures && !strings.EqualFold(feature.Strategy(), "TENANT") {
			continue
		}
		active := feature.Active()
		specs = append(specs, FeatureSpec{Key: feature.Key(), Enabled: &active})
	}
	sort.SliceStable(specs, func(i, j int) bool { return specs[i].Key < specs[j].Key })
	return specs, nil
}

func (e *Exporter) retentionRules(ctx context.Context) ([]RetentionRuleSpec, error) {
	var specs []RetentionRuleSpec
	result := e.Client.RetentionRules.List(ctx, retentionrules.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
	})
	for rule, err := range result.Items() {
		if err != nil {
			return nil, err
		}
		spec := RetentionRuleSpec{
			DataType:     rule.DataType(),
			FragmentType: wildcardToEmpty(rule.FragmentType()),
			Type:         wildcardToEmpty(rule.Get("type").String()),
			Source:       wildcardToEmpty(rule.Get("source").String()),
			MaximumAge:   rule.MaximumAge(),
		}
		if rule.Get("editable").Exists() && !rule.Editable() {
			editable := false
			spec.Editable = &editable
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

// inventoryRoles exports the inventory roles sorted by name. The permissions
// are sorted and the default type "*" is left out.
func (e *Exporter) inventoryRoles(ctx context.Context) ([]InventoryRoleSpec, error) {
	var specs []InventoryRoleSpec
	result := e.Client.UserRoles.Inventory.List(ctx, inventoryroles.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
	})
	for role, err := range result.Items() {
		if err != nil {
			return nil, err
		}
		spec := InventoryRoleSpec{Name: role.Name(), Description: role.Description()}
		for _, permission := range existingPermissions(role) {
			permission.Type = wildcardToEmpty(permission.Type)
			spec.Permissions = append(spec.Permissions, permission)
		}
		specs = append(specs, spec)
	}
	sort.SliceStable(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	return specs, nil
}

// globalRoles exports the global roles (user groups in the API) sorted by
// name, with their permissions sorted
func (e *Exporter) globalRoles(ctx context.Context) ([]GlobalRoleSpec, error) {
	var specs []GlobalRoleSpec
	result := e.Client.UserGroups.ListAll(ctx, usergroups.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
	})
	for group, err := range result.Items() {
		if err != nil {
			return nil, err
		}
		spec := GlobalRoleSpec{Name: group.Name(), Description: group.Get("description").String()}
		for _, ref := range group.Get("roles.references").Array() {
			// The ID of a permission is its name
			if name := cmp.Or(ref.Get("role.name").String(), ref.Get("role.id").String()); name != "" {
				spec.Permissions.Items = append(spec.Permissions.Items, name)
			}
		}
		sort.Strings(spec.Permissions.Items)
		specs = append(specs, spec)
	}
	sort.SliceStable(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	return specs, nil
}

func wildcardToEmpty(value string) string {
	if value == "*" {
		return ""
	}
	return value
}

func (e *Exporter) certificateAuthority(ctx context.Context) (*CertificateAuthoritySpec, error) {
	result := e.Client.TrustedCertificates.CertificateAuthority.Get(ctx, certificateauthority.GetOptions{})
	if result.Err != nil {
		if result.HTTPStatus == http.StatusNotFound {
			return nil, nil
		}
		return nil, result.Err
	}
	enabled := strings.EqualFold(result.Data.Status(), "ENABLED")
	spec := &CertificateAuthoritySpec{Enabled: &enabled}
	if value := result.Data.Get("autoRegistrationEnabled"); value.Exists() {
		autoRegistration := value.Bool()
		spec.AutoRegistrationEnabled = &autoRegistration
	}
	return spec, nil
}

// subscribedNames lists the names of the applications of the given types
// which the tenant is subscribed to but does not own, such as the built-in
// microservices and web applications
func (e *Exporter) subscribedNames(ctx context.Context, tenantID string, types ...string) ([]string, error) {
	var names []string
	result := e.Client.Applications.List(ctx, applications.ListOptions{
		ProvidedFor:       tenantID,
		Type:              strings.Join(types, ","),
		PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
	})
	for app, err := range result.Items() {
		if err != nil {
			return nil, err
		}
		names = append(names, app.Name())
	}
	sort.Strings(names)
	return names, nil
}

func (e *Exporter) microservices(ctx context.Context, tenantID string) ([]MicroserviceSpec, error) {
	names, err := e.subscribedNames(ctx, tenantID, "MICROSERVICE")
	var specs []MicroserviceSpec
	for _, name := range names {
		specs = append(specs, MicroserviceSpec{Name: name})
	}
	return specs, err
}

func (e *Exporter) applications(ctx context.Context, tenantID string) ([]ApplicationSpec, error) {
	names, err := e.subscribedNames(ctx, tenantID, "HOSTED", "EXTERNAL")
	var specs []ApplicationSpec
	for _, name := range names {
		specs = append(specs, ApplicationSpec{Name: name})
	}
	return specs, err
}

// MarshalManifest renders a manifest as YAML with the schema reference and a
// header comment. Fields which are not set are left out, and "$" is escaped
// as "$$" so values are loaded unchanged.
func MarshalManifest(manifest *Manifest, header string) ([]byte, error) {
	return marshalManifest(manifest, header)
}

// marshalManifest renders a manifest like MarshalManifest. Values which are
// exactly one of envRefs (such as "${RESOURCE_USER}") are not escaped, so
// they are expanded when the manifest is loaded.
func marshalManifest(manifest *Manifest, header string, envRefs ...string) ([]byte, error) {
	// The json tags omit unset fields, so convert via JSON and keep the
	// field order with a yaml.Node
	raw, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	var node yaml.Node
	if err := yaml.Unmarshal(raw, &node); err != nil {
		return nil, err
	}
	pruneYAMLNode(&node)
	if len(envRefs) > 0 {
		unescapeEnvRefs(&node, envRefs)
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# yaml-language-server: $schema=%s\n", SchemaID)
	for _, line := range strings.Split(header, "\n") {
		fmt.Fprintln(&buf, strings.TrimRight("# "+line, " "))
	}
	fmt.Fprintf(&buf, "#\n# Review it before applying it, e.g.: %s run <file> --dry\n\n", commandPrefix)

	if len(node.Content) == 0 || len(node.Content[0].Content) == 0 {
		buf.WriteString("{}\n")
		return buf.Bytes(), nil
	}
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(&node); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// unescapeEnvRefs restores the scalar values which pruneYAMLNode escaped and
// are exactly one of refs
func unescapeEnvRefs(node *yaml.Node, refs []string) {
	if node.Kind == yaml.ScalarNode {
		for _, ref := range refs {
			if node.Value == escapeEnv(ref) {
				node.Value = ref
			}
		}
		return
	}
	for _, child := range node.Content {
		unescapeEnvRefs(child, refs)
	}
}

// pruneYAMLNode switches JSON (flow) styles to block style, removes empty
// mappings and sequences, and escapes "$" in values so they are not expanded
// as environment variables when the manifest is loaded
func pruneYAMLNode(node *yaml.Node) {
	pruneYAMLNodeKeep(node, false)
}

// keepEmptyValuesUnder are keys whose values are data compared with the
// tenant (JSON schemas, custom fragments, expected test output), where an
// empty object or list is meaningful and must be kept
var keepEmptyValuesUnder = []string{"jsonSchema", "fragments", "expectedOutput", "dashboard"}

func pruneYAMLNodeKeep(node *yaml.Node, keepEmpty bool) {
	node.Style = 0
	switch node.Kind {
	case yaml.ScalarNode:
		node.Value = escapeEnv(node.Value)
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range node.Content {
			pruneYAMLNodeKeep(child, keepEmpty)
		}
	case yaml.MappingNode:
		content := node.Content[:0]
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			keepChild := keepEmpty || slices.Contains(keepEmptyValuesUnder, key.Value)
			pruneYAMLNodeKeep(key, keepEmpty)
			pruneYAMLNodeKeep(value, keepChild)
			if !keepEmpty && (value.Kind == yaml.MappingNode || value.Kind == yaml.SequenceNode) && len(value.Content) == 0 {
				continue
			}
			if keepChild && len(value.Content) == 0 {
				// An empty value must stay an empty value, not null
				if value.Kind == yaml.MappingNode || value.Kind == yaml.SequenceNode {
					value.Style = yaml.FlowStyle
				}
			}
			content = append(content, key, value)
		}
		node.Content = content
	}
}
