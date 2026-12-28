package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/inventory/managedobjects"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/model"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
)

// repositoryPageSize is the page size used to list the repositories
const repositoryPageSize = 2000

// maxInlineConfigurationSize is the largest configuration file which is
// exported as inline content
const maxInlineConfigurationSize = 256 * 1024

// maxOmittedNames is the number of items named in a note about omitted items
const maxOmittedNames = 5

// omittedItems collects the items an export leaves out by reason, so a
// repository with many of them gets one note per reason
type omittedItems struct {
	section string
	reasons []string
	items   map[string][]string
}

func newOmittedItems(section string) *omittedItems {
	return &omittedItems{section: section, items: map[string][]string{}}
}

func (o *omittedItems) add(reason, item string) {
	if _, ok := o.items[reason]; !ok {
		o.reasons = append(o.reasons, reason)
	}
	o.items[reason] = append(o.items[reason], item)
}

// messages returns one message per reason, naming the first items
func (o *omittedItems) messages() []string {
	var out []string
	for _, reason := range o.reasons {
		items := o.items[reason]
		names := strings.Join(items[:min(len(items), maxOmittedNames)], ", ")
		if more := len(items) - maxOmittedNames; more > 0 {
			names += fmt.Sprintf(" and %d more", more)
		}
		out = append(out, fmt.Sprintf("%d not exported (%s): %s", len(items), reason, names))
	}
	return out
}

func (o *omittedItems) note() {
	for _, message := range o.messages() {
		exportNote(o.section, message)
	}
}

// Reasons why an item of a repository is not exported
const (
	omitUploaded         = "the file is uploaded to Cumulocity; add the version with a source"
	omitNoVersions       = "no versions"
	omitDuplicate        = "same name as an earlier item, which is the one a run finds"
	omitDuplicateVersion = "same version as an earlier one, which is the one a run finds"
	omitPatch            = "firmware patches can't be declared in a manifest"
	omitNoType           = "no softwareType; a run would create a second item"
	omitInvalidEntry     = "not valid in a manifest"

	omitConfigUploaded = "the file is uploaded to Cumulocity; use --configuration-content to export its text"
	omitConfigNotText  = "the uploaded file is not a text file"
	omitConfigEmpty    = "the uploaded file is empty"
	omitConfigForeign  = "the file is uploaded to another tenant"
	omitConfigMissing  = "the uploaded file no longer exists"
)

var omitConfigTooLarge = fmt.Sprintf("the uploaded file is larger than %d KiB", maxInlineConfigurationSize/1024)

// repositoryObjects lists all managed objects of a type, oldest first
func (e *Exporter) repositoryObjects(ctx context.Context, objectType string, withParents bool) ([]jsonmodels.ManagedObject, error) {
	opts := managedobjects.ListOptions{
		Query:      model.NewInventoryQuery().AddFilterEqStr("type", objectType).AddOrderBy("creationTime").Build(),
		GetOptions: managedobjects.GetOptions{WithParents: withParents},
	}
	opts.PaginationOptions = pagination.PaginationOptions{PageSize: repositoryPageSize}

	seen := map[string]bool{}
	var objects []jsonmodels.ManagedObject
	for object, err := range e.Client.ManagedObjects.ListAll(ctx, opts).Items() {
		if err != nil {
			return nil, err
		}
		if !seen[object.ID()] {
			seen[object.ID()] = true
			objects = append(objects, object)
		}
	}
	return objects, nil
}

// repositoryVersions lists all software or firmware versions, grouped by the
// ID of the item they belong to. They are listed at once instead of per
// item, since repositories can have thousands of items.
func (e *Exporter) repositoryVersions(ctx context.Context, objectType string) (map[string][]jsonmodels.ManagedObject, error) {
	objects, err := e.repositoryObjects(ctx, objectType, true)
	if err != nil {
		return nil, err
	}
	versions := map[string][]jsonmodels.ManagedObject{}
	for _, object := range objects {
		for _, ref := range object.Get("additionParents.references").Array() {
			id := ref.Get("managedObject.id").String()
			versions[id] = append(versions[id], object)
		}
	}
	return versions, nil
}

// linkedVersions returns the versions of an item which an explicit entry can
// declare: with an external url or without a url. The fragment holds the
// version and url. The others are added to omitted.
func linkedVersions(label, fragment string, objects []jsonmodels.ManagedObject, omitted *omittedItems) []repositoryVersion {
	if len(objects) == 0 {
		omitted.add(omitNoVersions, label)
		return nil
	}
	seen := map[string]bool{}
	var versions []repositoryVersion
	for _, object := range objects {
		v := repositoryVersion{
			Version: object.Get(fragment + ".version").String(),
			URL:     object.Get(fragment + ".url").String(),
		}
		item := strings.TrimSpace(label + " " + v.Version)
		if object.Get("c8y_Patch").Exists() {
			omitted.add(omitPatch, item)
			continue
		}
		if seen[v.Version] {
			omitted.add(omitDuplicateVersion, item)
			continue
		}
		seen[v.Version] = true
		if isTenantBinaryURL(v.URL) {
			omitted.add(omitUploaded, item)
			continue
		}
		versions = append(versions, v)
	}
	return versions
}

// omitInvalid reports whether validation refuses an exported entry (such as a
// url which is not absolute), and adds it to omitted
func omitInvalid(errs []string, item string, omitted *omittedItems) bool {
	if len(errs) == 0 {
		return false
	}
	omitted.add(omitInvalidEntry, item+" ("+strings.TrimPrefix(errs[0], ": ")+")")
	return true
}

// byName sorts repository items by name; items with the same name stay in the
// order of their creation, which is the order a run looks them up in
func byName(a, b jsonmodels.ManagedObject) int {
	return strings.Compare(a.Name(), b.Name())
}

// software exports the versions of the software repository as explicit
// entries, sorted by name. Versions with an uploaded file are left out: the
// manifest would not have the file.
func (e *Exporter) software(ctx context.Context) ([]SoftwareSpec, error) {
	items, err := e.repositoryObjects(ctx, "c8y_Software", false)
	if err != nil {
		return nil, err
	}
	versions, err := e.repositoryVersions(ctx, "c8y_SoftwareBinary")
	if err != nil {
		return nil, fmt.Errorf("list versions: %w", err)
	}
	slices.SortStableFunc(items, byName)

	omitted := newOmittedItems(SectionSoftware)
	defer omitted.note()

	// A run looks an item up by name and softwareType, and by the device
	// type when it has one (see Syncer.ensureSoftwareItem)
	type key struct{ name, softwareType, deviceType string }
	seen := map[key]bool{}
	var specs []SoftwareSpec
	for _, item := range items {
		softwareType := item.Get("softwareType").String()
		deviceType := item.Get("c8y_Filter.type").String()
		label := softwareItemLabel(item.Name(), deviceType, softwareType)
		if softwareType == "" {
			omitted.add(omitNoType, label)
			continue
		}
		found := seen[key{item.Name(), softwareType, deviceType}]
		seen[key{item.Name(), softwareType, deviceType}] = true
		// The lookup without a device type also finds the items which have one
		seen[key{item.Name(), softwareType, ""}] = true
		if found {
			omitted.add(omitDuplicate, label)
			continue
		}
		for _, v := range linkedVersions(label, "c8y_Software", versions[item.ID()], omitted) {
			spec := SoftwareSpec{
				Name:        item.Name(),
				Version:     v.Version,
				Type:        softwareType,
				Description: item.Get("description").String(),
				DeviceType:  deviceType,
				URL:         v.URL,
			}
			errs := validateExplicitSoftware("", spec)
			if spec.Name == "" {
				errs = append(errs, "name is required")
			}
			if !omitInvalid(errs, label+" "+v.Version, omitted) {
				specs = append(specs, spec)
			}
		}
	}
	return specs, nil
}

// firmware exports the versions of the firmware repository as explicit
// entries, sorted by name. Versions with an uploaded file and patches are
// left out.
func (e *Exporter) firmware(ctx context.Context) ([]FirmwareSpec, error) {
	items, err := e.repositoryObjects(ctx, "c8y_Firmware", false)
	if err != nil {
		return nil, err
	}
	versions, err := e.repositoryVersions(ctx, "c8y_FirmwareBinary")
	if err != nil {
		return nil, fmt.Errorf("list versions: %w", err)
	}
	slices.SortStableFunc(items, byName)

	omitted := newOmittedItems(SectionFirmware)
	defer omitted.note()

	seen := map[string]bool{}
	var specs []FirmwareSpec
	for _, item := range items {
		if seen[item.Name()] {
			omitted.add(omitDuplicate, item.Name())
			continue
		}
		seen[item.Name()] = true
		for _, v := range linkedVersions(item.Name(), "c8y_Firmware", versions[item.ID()], omitted) {
			spec := FirmwareSpec{
				Name:        item.Name(),
				Description: item.Get("description").String(),
				DeviceType:  item.Get("c8y_Filter.type").String(),
				Version:     v.Version,
				URL:         v.URL,
			}
			if !omitInvalid(validateExplicitFirmware("", spec), item.Name()+" "+v.Version, omitted) {
				specs = append(specs, spec)
			}
		}
	}
	return specs, nil
}

// configuration exports the items of the configuration repository sorted by
// name. Items with an uploaded file are exported with the text of the file
// when ConfigurationContent is set, and left out otherwise.
func (e *Exporter) configuration(ctx context.Context) ([]ConfigurationSpec, error) {
	items, err := e.repositoryObjects(ctx, "c8y_ConfigurationDump", false)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(items, byName)

	omitted := newOmittedItems(SectionConfiguration)
	defer omitted.note()

	type key struct{ name, configurationType string }
	seen := map[key]bool{}
	var specs []ConfigurationSpec
	for _, item := range items {
		spec := ConfigurationSpec{
			Name:              item.Name(),
			ConfigurationType: item.Get("configurationType").String(),
			Description:       item.Get("description").String(),
			DeviceType:        item.Get("deviceType").String(),
			URL:               item.Get("url").String(),
		}
		label := fmt.Sprintf("%s (%s)", spec.Name, spec.ConfigurationType)
		if seen[key{spec.Name, spec.ConfigurationType}] {
			omitted.add(omitDuplicate, label)
			continue
		}
		seen[key{spec.Name, spec.ConfigurationType}] = true

		if isTenantBinaryURL(spec.URL) {
			reason, err := e.inlineConfiguration(ctx, &spec)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", label, err)
			}
			if reason != "" {
				omitted.add(reason, label)
				continue
			}
		}

		errs := validateExplicitConfiguration("", spec)
		if spec.ConfigurationType == "" {
			errs = append(errs, "configurationType is required")
		}
		if !omitInvalid(errs, label, omitted) {
			specs = append(specs, spec)
		}
	}
	return specs, nil
}

// inlineConfiguration replaces the url of an uploaded configuration file with
// the text of the file. It returns the reason when that is not possible.
func (e *Exporter) inlineConfiguration(ctx context.Context, spec *ConfigurationSpec) (string, error) {
	if !e.ConfigurationContent {
		return omitConfigUploaded, nil
	}
	parsed, err := url.Parse(spec.URL)
	if err != nil || !slices.ContainsFunc(e.tenantHosts, func(host string) bool { return strings.EqualFold(host, parsed.Host) }) {
		// The same ID can be another file in this tenant
		return omitConfigForeign, nil
	}
	id := parsed.Path[strings.LastIndex(parsed.Path, "/")+1:]

	binary := e.Client.ManagedObjects.Get(ctx, id, managedobjects.GetOptions{})
	if binary.Err != nil {
		if binary.HTTPStatus == http.StatusNotFound {
			return omitConfigMissing, nil
		}
		return "", fmt.Errorf("get the uploaded file: %w", binary.Err)
	}
	if binary.Data.Get("length").Int() > maxInlineConfigurationSize {
		return omitConfigTooLarge, nil
	}

	download := e.Client.Binaries.Download(ctx, id)
	if download.Err != nil {
		return "", fmt.Errorf("download the uploaded file: %w", download.Err)
	}
	defer download.Data.Close()
	content, err := io.ReadAll(io.LimitReader(download.Data.Reader(), maxInlineConfigurationSize+1))
	if err != nil {
		return "", fmt.Errorf("download the uploaded file: %w", err)
	}
	switch {
	case len(content) > maxInlineConfigurationSize:
		return omitConfigTooLarge, nil
	case len(content) == 0:
		return omitConfigEmpty, nil
	case !isInlineText(content):
		return omitConfigNotText, nil
	}

	spec.URL = ""
	spec.Content = string(content)
	if name := binary.Data.Name(); name != spec.Name && !strings.ContainsAny(name, `/\`) {
		spec.Filename = name
	}
	return "", nil
}

// isInlineText reports whether a file can be written into a manifest and read
// back unchanged: UTF-8 text without control characters
func isInlineText(content []byte) bool {
	if !utf8.Valid(content) {
		return false
	}
	return !strings.ContainsFunc(string(content), func(r rune) bool {
		return r == '\uFEFF' || (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t')
	})
}
