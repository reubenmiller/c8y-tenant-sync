package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/tidwall/gjson"
)

// Manifest-only keys of the firmware, software and configuration entries of
// a version's module payload. An entry with versionSelector or
// fromRepository: true references an item of the tenant's repository, like
// a device profile entry; the keys are removed before the version is sent.
const (
	moduleRefSelector    = "versionSelector"
	moduleRefPrereleases = "includePrereleases"
	moduleRefRepository  = "fromRepository"
)

var moduleRefKeys = []string{moduleRefSelector, moduleRefPrereleases, moduleRefRepository}

// moduleRef is a resolved repository reference of a module payload
type moduleRef struct {
	// path is the gjson path of the entry in the modules array, e.g.
	// 0.payload.software.1
	path string
	// label names the entry in messages, e.g. software tedge
	label string
	// selector is the versionSelector (empty for an exact version)
	selector string
	// version is the resolved version (empty for configuration)
	version string
}

// moduleEntry is an entry of a module payload with its kind and path
type moduleEntry struct {
	kind   string // firmware, software or configuration
	path   string
	fields map[string]any
}

// moduleEntries returns the firmware, software and configuration entries of
// modules (decoded JSON), in order
func moduleEntries(modules []any) []moduleEntry {
	var entries []moduleEntry
	for i, module := range modules {
		payload, _ := asMap(module)["payload"].(map[string]any)
		if payload == nil {
			continue
		}
		prefix := strconv.Itoa(i) + ".payload."
		if firmware, ok := payload["firmware"].(map[string]any); ok {
			entries = append(entries, moduleEntry{"firmware", prefix + "firmware", firmware})
		}
		for _, kind := range []string{"software", "configuration"} {
			items, _ := payload[kind].([]any)
			for j, item := range items {
				if fields, ok := item.(map[string]any); ok {
					entries = append(entries, moduleEntry{kind, prefix + kind + "." + strconv.Itoa(j), fields})
				}
			}
		}
	}
	return entries
}

func asMap(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

// isRepositoryRef reports whether a payload entry references the repository
func isRepositoryRef(fields map[string]any) bool {
	selector, _ := fields[moduleRefSelector].(string)
	fromRepository, _ := fields[moduleRefRepository].(bool)
	return selector != "" || fromRepository
}

// hasModuleRefs reports whether a version's modules reference the repository
func (v DeploymentVersionSpec) hasModuleRefs() bool {
	modules, _ := jsonValue(v.modules())
	list, _ := modules.([]any)
	for _, entry := range moduleEntries(list) {
		if isRepositoryRef(entry.fields) {
			return true
		}
	}
	return false
}

// copyModules returns a deep copy of the version's modules as decoded JSON
func (v DeploymentVersionSpec) copyModules() []any {
	modules, _ := jsonValue(v.modules())
	list, _ := modules.([]any)
	if list == nil {
		list = []any{}
	}
	return list
}

// resolveModules returns the modules to send for the version: repository
// references are resolved to a version and url with client (the same lookups
// as device profiles), and the manifest-only keys are removed. Entries
// without a reference are sent as written.
func resolveModules(ctx context.Context, client *api.Client, version DeploymentVersionSpec) ([]any, []moduleRef, error) {
	modules := version.copyModules()
	var refs []moduleRef
	for _, entry := range moduleEntries(modules) {
		fields := entry.fields
		if !isRepositoryRef(fields) {
			continue
		}
		selector, _ := fields[moduleRefSelector].(string)
		prereleases, _ := fields[moduleRefPrereleases].(bool)
		name, _ := fields["name"].(string)
		exact, _ := fields["version"].(string)
		explicitURL, _ := fields["url"].(string)
		ref := moduleRef{path: entry.path, selector: selector}
		for _, key := range moduleRefKeys {
			delete(fields, key)
		}

		switch entry.kind {
		case "firmware", "software":
			softwareType, _ := fields["softwareType"].(string)
			ref.label = entry.kind + " " + name
			list := func() ([]repositoryVersion, error) { return listFirmwareVersions(ctx, client, name) }
			lookup := func() (string, error) { return lookupFirmwareVersionURL(ctx, client, name, exact) }
			if entry.kind == "software" {
				list = func() ([]repositoryVersion, error) { return listSoftwareVersions(ctx, client, name, softwareType) }
				lookup = func() (string, error) { return lookupSoftwareVersionURL(ctx, client, name, softwareType, exact) }
			}
			resolved, urlLookup, err := resolveVersion(exact, selector, prereleases, list, lookup)
			if err != nil {
				return nil, nil, fmt.Errorf("%s (%s): %w", ref.label, versionLabel(exact, selector), err)
			}
			fields["version"] = resolved
			ref.version = resolved
			if explicitURL == "" {
				url, err := urlLookup()
				if err != nil {
					return nil, nil, fmt.Errorf("%s/%s: %w", ref.label, resolved, err)
				}
				fields["url"] = url
			}
		case "configuration":
			// The API stores a configuration entry as type and url: the name
			// only selects the repository item
			delete(fields, "name")
			configurationType, _ := fields["type"].(string)
			ref.label = "configuration " + name
			if explicitURL == "" {
				url, err := lookupConfigurationURL(ctx, client, name, configurationType)
				if err != nil {
					return nil, nil, fmt.Errorf("%s: %w", ref.label, err)
				}
				fields["url"] = url
			}
		}
		refs = append(refs, ref)
	}
	return modules, refs, nil
}

// moduleSkeleton returns the modules of a version without what a repository
// reference resolves (the selected version, and the url when the manifest
// has none) and without the manifest-only keys. A published version is
// compared with it: its references were resolved when it was created, and a
// newer item in the repository does not change it.
func moduleSkeleton(version DeploymentVersionSpec) []any {
	modules := version.copyModules()
	for _, entry := range moduleEntries(modules) {
		fields := entry.fields
		if !isRepositoryRef(fields) {
			continue
		}
		if selector, _ := fields[moduleRefSelector].(string); selector != "" {
			delete(fields, "version")
		}
		if url, _ := fields["url"].(string); url == "" {
			delete(fields, "url")
		}
		if entry.kind == "configuration" {
			delete(fields, "name")
		}
		for _, key := range moduleRefKeys {
			delete(fields, key)
		}
	}
	return modules
}

// newerReferences describes the version selectors of a published version
// which now select another version than the one it was published with, e.g.
// "software tedge: 1.7.0 is selected now (published with 1.6.0)"
func newerReferences(refs []moduleRef, storedModules string) []string {
	var notes []string
	for _, ref := range refs {
		if ref.selector == "" || ref.version == "" {
			continue
		}
		stored := gjson.Get(storedModules, ref.path+".version").String()
		if stored != "" && stored != ref.version {
			notes = append(notes, fmt.Sprintf("%s: %s is selected now (published with %s)", ref.label, ref.version, stored))
		}
	}
	return notes
}

// describeModuleRefs describes the resolved references, e.g. "software
// tedge 1.6.0, configuration agent"
func describeModuleRefs(refs []moduleRef) string {
	parts := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref.version != "" {
			parts = append(parts, ref.label+" "+ref.version)
		} else {
			parts = append(parts, ref.label)
		}
	}
	return strings.Join(parts, ", ")
}

// validateModuleRefs checks the repository references of a version's
// modules: firmware and software need a name and either an exact version or
// a valid versionSelector, configuration needs a name
func validateModuleRefs(label string, version DeploymentVersionSpec) []string {
	var errs []string
	modules := version.copyModules()
	for _, entry := range moduleEntries(modules) {
		fields := entry.fields
		entryLabel := fmt.Sprintf("%s.modules.%s", label, entry.path)
		if _, ok := fields[moduleRefRepository]; ok {
			if _, isBool := fields[moduleRefRepository].(bool); !isBool {
				errs = append(errs, entryLabel+": fromRepository must be true or false")
				continue
			}
		}
		if raw, ok := fields[moduleRefSelector]; ok {
			if _, isString := raw.(string); !isString {
				errs = append(errs, entryLabel+": versionSelector must be a string")
				continue
			}
		}
		selector, _ := fields[moduleRefSelector].(string)
		if !isRepositoryRef(fields) {
			if _, ok := fields[moduleRefPrereleases]; ok {
				errs = append(errs, entryLabel+": includePrereleases needs versionSelector")
			}
			continue
		}
		name, _ := fields["name"].(string)
		if strings.TrimSpace(name) == "" {
			errs = append(errs, entryLabel+": name is required to look the item up in the repository")
		}
		if entry.kind == "configuration" {
			if selector != "" {
				errs = append(errs, entryLabel+": versionSelector is only supported for firmware and software (use fromRepository: true)")
			}
			continue
		}
		version, _ := fields["version"].(string)
		switch {
		case selector != "" && version != "":
			errs = append(errs, entryLabel+": version and versionSelector are mutually exclusive")
		case selector == "" && version == "":
			errs = append(errs, entryLabel+": version or versionSelector is required to look the item up in the repository")
		case selector != "":
			if _, err := ParseVersionSelector(selector); err != nil {
				errs = append(errs, fmt.Sprintf("%s: versionSelector: %v", entryLabel, err))
			}
		}
	}
	return errs
}
