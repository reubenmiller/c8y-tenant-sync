package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/ui/plugins"
	"github.com/spf13/cobra"
)

// Output formats of validate
const (
	OutputText = "text"
	OutputJSON = "json"
)

// validateOutputs lists the values of validate --output
var validateOutputs = []string{OutputText, OutputJSON}

// validateFormatVersion is the shape version of the validate -o json output
const validateFormatVersion = 1

func newValidateCmd() *cobra.Command {
	var manifestFlags []string
	var checkSources, verbose, allowRemoteCommands bool
	var output string
	cmd := &cobra.Command{
		Use:   "validate [manifest.yaml...]",
		Short: "Validate a manifest file",
		Long: `Validate a manifest file without connecting to Cumulocity.

Unknown fields are errors. Use --check-sources to also resolve every source (local
paths must exist, GitHub releases must have matching assets).

Several manifests (several arguments or repeated --manifest flags) are validated and merged
in order, like files included in that order: later files win.

A manifest can also be an http(s) URL. Hooks and commands of remote manifests
are errors unless --allow-remote-commands is set.

Use - to read a manifest from stdin. Its relative paths are based on the
current directory.

With -o json, one JSON document is written to stdout, also when the manifest is
invalid: valid, the manifests and included files, the item count of every section
which is set, and the errors and warnings with their code, file, line, path in the
manifest, section, message and a hint. The exit code is 0 when the manifest is valid
and 1 otherwise.`,
		Example: formatExamples(
			example{"validate tenant.yaml", "Validate the manifest schema (unknown fields are errors)"},
			example{"validate base.yaml prod.yaml", "Validate the merge of two manifests (prod.yaml wins)"},
			example{"validate https://example.com/tenant.yaml", "Validate a manifest fetched from a URL"},
			example{"validate - < tenant.yaml", "Validate a manifest read from stdin"},
			example{"validate tenant.yaml --check-sources", "Also check that every local path exists and every GitHub release has matching assets"},
			example{"validate tenant.yaml -o json", "Print the result as JSON, with the path and a hint for every error"},
			example{"validate tenant.yaml --check-sources -o json", "Also resolve every source and print the result as JSON"},
		),
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeManifestFileList,
		RunE: func(cmd *cobra.Command, args []string) error {
			format := strings.ToLower(strings.TrimSpace(output))
			if !slices.Contains(validateOutputs, format) {
				return fmt.Errorf("invalid --output %q: use %s", output, strings.Join(validateOutputs, " or "))
			}
			configureLogging(verbose, false)
			manifestPaths, err := manifestPathsFromArgs(manifestFlags, args)
			if err != nil {
				return err
			}
			if format == OutputJSON {
				return runValidateJSON(manifestPaths, checkSources, allowRemoteCommands)
			}
			return runValidate(manifestPaths, checkSources, allowRemoteCommands)
		},
	}
	cmd.Flags().StringArrayVar(&manifestFlags, "manifest", nil, "Path or URL of the tenant manifest file, or - to read it from stdin (default: tenant.yaml); repeat to merge several manifests in order (later files win)")
	cmd.Flags().BoolVar(&checkSources, "check-sources", false, "Also resolve every source (local paths must exist, GitHub releases must have matching assets)")
	cmd.Flags().BoolVar(&allowRemoteCommands, "allow-remote-commands", false, "Allow hooks and commands in manifests fetched from a URL")
	cmd.Flags().BoolVar(&verbose, "verbose", false, "Enable detailed logging")
	cmd.Flags().StringVarP(&output, "output", "o", OutputText, "Output format: text or json (json writes one JSON document to stdout, also when the manifest is invalid)")
	_ = cmd.RegisterFlagCompletionFunc("manifest", completeManifestFileList)
	_ = cmd.RegisterFlagCompletionFunc("output", cobra.FixedCompletions(validateOutputs, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

// sectionCount is the item count of a section in the validate output
type sectionCount struct {
	Section string
	Count   int
}

// sourceCheck is the result of resolving one source (--check-sources)
type sourceCheck struct {
	Path    string `json:"path"`
	OK      bool   `json:"ok"`
	Files   int    `json:"files,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Error   string `json:"error,omitempty"`
	Skipped string `json:"skipped,omitempty"`
}

// validateResult is what validate found, rendered as text or JSON
type validateResult struct {
	FormatVersion int                 `json:"formatVersion"`
	Valid         bool                `json:"valid"`
	Manifests     []string            `json:"manifests"`
	Includes      []string            `json:"includes"`
	Sections      map[string]int      `json:"sections,omitempty"`
	Errors        []ValidationProblem `json:"errors"`
	Warnings      []ValidationProblem `json:"warnings"`
	Sources       []sourceCheck       `json:"sources,omitempty"`

	// counts are the item counts of every section, for the text output
	counts []sectionCount
	// warnings are the warning texts, for the text output
	warnings []string
	// checkedSources is set when the sources were resolved
	checkedSources bool
	// loadErr is the error of loading the manifests
	loadErr error
}

// sourceFailures returns the number of sources which failed to resolve
func (r *validateResult) sourceFailures() int {
	failures := 0
	for _, check := range r.Sources {
		if !check.OK && check.Skipped == "" {
			failures++
		}
	}
	return failures
}

// collectValidation loads the manifests and checks them (and their sources
// with checkSources). An error which keeps the validation from finishing
// (other than an invalid manifest) is returned.
func collectValidation(manifestPaths []string, checkSources, allowRemoteCommands bool) (*validateResult, error) {
	result := &validateResult{
		FormatVersion: validateFormatVersion,
		Manifests:     make([]string, 0, len(manifestPaths)),
		Includes:      []string{},
		Errors:        []ValidationProblem{},
		Warnings:      []ValidationProblem{},
	}
	for _, path := range manifestPaths {
		result.Manifests = append(result.Manifests, manifestDisplayName(path))
	}

	manifest, err := LoadManifestsWith(manifestPaths, LoadOptions{AllowRemoteCommands: allowRemoteCommands})
	if err != nil {
		result.loadErr = err
		result.Errors = append(result.Errors, structureErrors(err, manifestPaths)...)
		var manifestErr *ManifestError
		if errors.As(err, &manifestErr) && manifestErr.merged && manifestErr.includes != nil {
			result.Includes = manifestErr.includes
		}
		return result, nil
	}
	defer manifest.Cleanup()
	if manifest.IncludedFiles != nil {
		result.Includes = manifest.IncludedFiles
	}
	// Problems of the merged manifest name the file only when there is one
	mergedFile := ""
	if len(manifestPaths) == 1 && len(manifest.IncludedFiles) == 0 {
		mergedFile = rootDisplayName(manifestPaths[0])
	}

	result.counts = manifestSectionCounts(manifest)
	result.Sections = manifestSetSections(manifest)

	if checkSources {
		result.checkedSources = true
		contextPaths, err := checkManifestSources(manifest, manifestPaths[0], result)
		if err != nil {
			return nil, err
		}
		result.warnings = append(manifest.ExtensionReferenceWarnings(contextPaths), manifest.UserWarnings()...)
	} else {
		result.warnings = append(manifest.ExtensionReferenceWarnings(nil), manifest.UserWarnings()...)
	}
	result.Warnings = append(result.Warnings, structureWarnings(result.warnings, mergedFile)...)
	for _, check := range result.Sources {
		if !check.OK && check.Skipped == "" {
			result.Errors = append(result.Errors, newProblem(problemSource, "", 0, check.Path, check.Error))
		}
	}
	result.Valid = len(result.Errors) == 0
	return result, nil
}

// manifestSectionCounts returns the item counts of the sections shown by
// validate, in their order
func manifestSectionCounts(manifest *Manifest) []sectionCount {
	caCount := 0
	if manifest.CertificateAuthority != nil {
		caCount = 1
	}
	loginCount := 0
	if manifest.LoginOptions != nil {
		loginCount = 1
	}
	dtmCount := 0
	if manifest.DigitalTwin != nil {
		dtmCount = len(manifest.DigitalTwin.PropertyDefinitions) + len(manifest.DigitalTwin.AssetDefinitions)
	}
	return []sectionCount{
		{SectionTenantOptions, len(manifest.TenantOptions)},
		{SectionAlarmMapping, manifest.AlarmMapping.Len()},
		{SectionFeatures, len(manifest.Features)},
		{SectionRetentionRules, len(manifest.RetentionRules)},
		{SectionCertificateAuthority, caCount},
		{SectionTrustedCertificates, len(manifest.TrustedCertificates)},
		{SectionCertificateRevocations, len(manifest.CertificateRevocationLists)},
		{SectionMicroservices, len(manifest.Microservices)},
		{SectionExtensions, len(manifest.Extensions)},
		{SectionApplications, len(manifest.Applications)},
		{SectionDeviceGroups, len(manifest.DeviceGroups)},
		{SectionSmartGroups, len(manifest.SmartGroups)},
		{SectionGlobalRoles, len(manifest.GlobalRoles)},
		{SectionInventoryRoles, len(manifest.InventoryRoles)},
		{SectionUsers, len(manifest.Users)},
		{SectionGlobalRoleAssignments, len(manifest.GlobalRoleAssignments)},
		{SectionLoginOptions, loginCount},
		{SectionDashboards, len(manifest.Dashboards)},
		{SectionSoftware, len(manifest.Software)},
		{SectionFirmware, len(manifest.Firmware)},
		{SectionConfiguration, len(manifest.Configuration)},
		{SectionSmartRest, len(manifest.SmartRestTemplates)},
		{SectionDigitalTwin, dtmCount},
		{SectionSmartFunctions, len(manifest.SmartFunctions)},
		{SectionDeviceProfiles, len(manifest.DeviceProfiles)},
		{SectionDeploymentManager, manifest.DeploymentManager.count()},
	}
}

// manifestSetSections returns the top-level keys which are set in the
// manifest with their item count: the length of a list or map, the items of
// a managed list, and 1 for an object
func manifestSetSections(manifest *Manifest) map[string]int {
	sections := map[string]int{}
	value := reflect.ValueOf(manifest).Elem()
	for i := 0; i < value.NumField(); i++ {
		field := value.Type().Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if !field.IsExported() || name == "" || name == "-" {
			continue
		}
		fieldValue := value.Field(i)
		switch {
		case fieldValue.Kind() == reflect.Slice || fieldValue.Kind() == reflect.Map:
			if fieldValue.Len() > 0 {
				sections[name] = fieldValue.Len()
			}
		case fieldValue.IsZero():
		default:
			// A managed list counts its items (a mode without items is set
			// too: mode exact removes everything); any other object is 1
			if list, ok := fieldValue.Interface().(interface{ Len() int }); ok {
				sections[name] = list.Len()
			} else {
				sections[name] = 1
			}
		}
	}
	return sections
}

// checkManifestSources resolves every source of the manifest into
// result.Sources and returns the context paths of the extension archives
func checkManifestSources(manifest *Manifest, manifestPath string, result *validateResult) (map[string]string, error) {
	resolver := NewSourceResolver(manifestBaseDir(manifestPath), "", true).withSources(manifest.Sources)

	check := func(section string, index int, source Source) {
		label := fmt.Sprintf("%s[%d]", section, index)
		files, err := resolver.Resolve(source)
		if err != nil {
			result.Sources = append(result.Sources, sourceCheck{Path: label, Error: err.Error()})
			return
		}
		result.Sources = append(result.Sources, sourceCheck{Path: label, OK: true, Files: len(files)})
	}

	for i, spec := range manifest.Software {
		if spec.IsExplicit() {
			continue // no source to resolve
		}
		check(SectionSoftware, i, spec.Source)
	}
	for i, spec := range manifest.Firmware {
		if spec.IsExplicit() {
			continue // no source to resolve
		}
		check(SectionFirmware, i, spec.resolvedSource())
	}
	for i, spec := range manifest.Configuration {
		if spec.IsExplicit() {
			continue // no source to resolve
		}
		check(SectionConfiguration, i, spec.Source)
	}
	for i, spec := range manifest.SmartRestTemplates {
		check(SectionSmartRest, i, spec.resolvedSource())
	}
	if manifest.DigitalTwin != nil {
		for _, key := range manifest.DigitalTwin.keys() {
			for i, entry := range key.specs {
				if entry.Source != nil {
					check(SectionDigitalTwin+"."+key.name, i, resolvedDigitalTwinSource(*entry.Source))
				}
			}
		}
	}
	for i, spec := range manifest.Dashboards {
		if spec.Absent() {
			continue
		}
		oneFile := func(label string, source Source, read func(path string) error) {
			files, err := resolver.Resolve(source)
			if err == nil {
				err = checkDashboardFiles(files)
			}
			if err == nil && files[0].Path != "" {
				if _, statErr := os.Stat(files[0].Path); statErr == nil {
					err = read(files[0].Path)
				}
			}
			if err != nil {
				result.Sources = append(result.Sources, sourceCheck{Path: label, Error: err.Error()})
				return
			}
			result.Sources = append(result.Sources, sourceCheck{Path: label, OK: true, Files: len(files)})
		}
		label := fmt.Sprintf("%s[%d]", SectionDashboards, i)
		if spec.Source != nil {
			oneFile(label, resolvedDashboardSource(*spec.Source), func(path string) error {
				_, _, err := loadDashboardFile(spec, path)
				return err
			})
		}
		for j, file := range spec.Files {
			oneFile(fmt.Sprintf("%s.files[%d]", label, j), file.Source, func(string) error { return nil })
		}
	}
	for i, spec := range manifest.SmartFunctions {
		if spec.IsInline() {
			continue // no source to resolve
		}
		check(SectionSmartFunctions, i, spec.resolvedSource())
	}
	for i, spec := range manifest.Microservices {
		if spec.Source != nil {
			check(SectionMicroservices, i, *spec.Source)
		}
	}
	// Extension archives are downloaded to compare the name in their
	// cumulocity.json; their context paths can also be referenced
	contextPaths := map[string]string{}
	if len(manifest.Extensions) > 0 {
		workDir, err := os.MkdirTemp("", "tenant-sync-validate-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(workDir)
		downloader := NewSourceResolver(manifestBaseDir(manifestPath), workDir, false).withSources(manifest.Sources)
		for i, spec := range manifest.Extensions {
			label := fmt.Sprintf("%s[%d]", SectionExtensions, i)
			info, err := checkExtensionArchive(downloader, spec)
			if info.Name != "" && info.ContextPath != "" {
				// Also when the name does not match, for the suggestions
				contextPaths[info.ContextPath] = info.Name
			}
			if err != nil {
				result.Sources = append(result.Sources, sourceCheck{Path: label, Error: err.Error()})
				continue
			}
			result.Sources = append(result.Sources, sourceCheck{
				Path:   label,
				OK:     true,
				Files:  1,
				Detail: fmt.Sprintf("%s %s (context path %s)", info.Name, info.Version, info.ContextPath),
			})
		}
	}
	for i, spec := range manifest.Applications {
		switch {
		case spec.Source != nil && spec.Source.Parent != nil:
			// Read from the tenant during the sync
			result.Sources = append(result.Sources, sourceCheck{
				Path:    fmt.Sprintf("%s[%d]", SectionApplications, i),
				OK:      true,
				Skipped: "cloned from the parent tenant during the sync (not checked)",
			})
		case spec.Source != nil:
			check(SectionApplications, i, *spec.Source)
		}
	}
	for i, spec := range manifest.TrustedCertificates {
		check(SectionTrustedCertificates, i, spec.resolvedSource())
	}
	for i, spec := range manifest.CertificateRevocationLists {
		check(SectionCertificateRevocations, i, spec.resolvedSource())
	}
	return contextPaths, nil
}

// runValidate validates the manifests and prints the result as text
func runValidate(manifestPaths []string, checkSources, allowRemoteCommands bool) error {
	result, err := collectValidation(manifestPaths, checkSources, allowRemoteCommands)
	if err != nil {
		return err
	}
	return printValidateText(result)
}

// printValidateText prints the result as text and returns the error of an
// invalid manifest or of failed sources
func printValidateText(result *validateResult) error {
	if result.loadErr != nil {
		return result.loadErr
	}
	if len(result.Manifests) == 1 {
		fmt.Printf("✓ %s is valid\n", result.Manifests[0])
	} else {
		fmt.Printf("✓ %s are valid\n", strings.Join(result.Manifests, ", "))
	}
	for _, file := range result.Includes {
		fmt.Printf("  includes %s\n", file)
	}
	fmt.Println()
	for _, count := range result.counts {
		printSectionCount(count.Section, count.Count)
	}

	if !result.checkedSources {
		printWarnings(result.warnings)
		return nil
	}

	fmt.Println("\nChecking sources...")
	for _, check := range result.Sources {
		switch {
		case check.Skipped != "":
			fmt.Printf("  - %s: %s\n", check.Path, check.Skipped)
		case !check.OK:
			fmt.Printf("  ✗ %s: %s\n", check.Path, check.Error)
		case check.Detail != "":
			fmt.Printf("  ✓ %s: %s\n", check.Path, check.Detail)
		default:
			fmt.Printf("  ✓ %s: %d file(s)\n", check.Path, check.Files)
		}
	}

	printWarnings(result.warnings)

	if failures := result.sourceFailures(); failures > 0 {
		return fmt.Errorf("%d source(s) failed to resolve", failures)
	}
	fmt.Println("\n✓ All sources resolved")
	return nil
}

// runValidateJSON validates the manifests and prints the result as one JSON
// document. An invalid manifest returns errExitFailures (the errors are in
// the document).
func runValidateJSON(manifestPaths []string, checkSources, allowRemoteCommands bool) error {
	result, err := collectValidation(manifestPaths, checkSources, allowRemoteCommands)
	if err != nil {
		result = &validateResult{
			FormatVersion: validateFormatVersion,
			Manifests:     []string{},
			Includes:      []string{},
			Errors:        []ValidationProblem{newProblem(problemLoad, "", 0, "", err.Error())},
			Warnings:      []ValidationProblem{},
		}
		for _, path := range manifestPaths {
			result.Manifests = append(result.Manifests, manifestDisplayName(path))
		}
	}
	return printValidateJSON(os.Stdout, result)
}

// printValidateJSON writes the result as indented JSON
func printValidateJSON(w io.Writer, result *validateResult) error {
	out, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	if _, err := w.Write(append(out, '\n')); err != nil {
		return err
	}
	if !result.Valid {
		return errExitFailures
	}
	return nil
}

func printSectionCount(section string, count int) {
	fmt.Printf("  %-27s %d item(s)\n", section+":", count)
}

// checkExtensionArchive downloads the extension archive and checks that the
// name in its cumulocity.json matches the entry
func checkExtensionArchive(resolver *SourceResolver, spec ExtensionSpec) (plugins.ManifestFile, error) {
	info := plugins.ManifestFile{}
	files, err := resolver.Resolve(spec.Source)
	if err != nil {
		return info, err
	}
	if len(files) != 1 || files[0].Path == "" {
		return info, fmt.Errorf("must resolve to exactly one local file, got %d", len(files))
	}
	if err := plugins.GetManifestContents(files[0].Path, &info); err != nil {
		return info, fmt.Errorf("%s: %w", files[0].Filename, err)
	}
	if !sameName(info.Name, spec.Name) {
		return info, fmt.Errorf("%s contains the extension %q, not %q: set name to %q", files[0].Filename, info.Name, spec.Name, info.Name)
	}
	return info, nil
}

// printWarnings prints manifest warnings (which do not fail validation)
func printWarnings(warnings []string) {
	if len(warnings) == 0 {
		return
	}
	fmt.Println()
	for _, warning := range warnings {
		fmt.Printf("  ⚠ %s\n", warning)
	}
}
