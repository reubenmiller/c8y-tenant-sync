package main

import (
	"context"
	"fmt"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/repository/configuration"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/repository/firmware/firmwareitems"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/repository/firmware/firmwareversions"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/repository/software/softwareitems"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/repository/software/softwareversions"
)

// SyncDeviceProfiles creates/updates device profiles (type c8y_Profile)
// referencing firmware, software and configuration items in the tenant.
// References are resolved to their binary URLs, which is why this section
// runs after the repository sections.
func (s *Syncer) SyncDeviceProfiles(ctx context.Context, specs []DeviceProfileSpec) error {
	for _, spec := range specs {
		if s.DryRun {
			s.record(SectionDeviceProfiles, spec.Name, ActionPlanned, "", nil)
			continue
		}

		body, err := s.buildProfileBody(ctx, spec)
		if err != nil {
			s.record(SectionDeviceProfiles, spec.Name, ActionFailed, "resolve references", err)
			continue
		}

		query := fmt.Sprintf("type eq 'c8y_Profile' and name eq '%s'", escapeQueryValue(spec.Name))
		result := s.Client.ManagedObjects.GetOrCreateWith(ctx, body, query)
		if result.Err != nil {
			s.record(SectionDeviceProfiles, spec.Name, ActionFailed, "", result.Err)
			continue
		}

		action := actionFromResult(result.Status, result.Meta)
		if action != ActionCreated {
			// Profile already existed: update it only when it differs from the
			// manifest so re-applying an unchanged manifest is a no-op.
			// The c8y_TenantSync annotation is deliberately not compared.
			upToDate := jsonEqual(body["c8y_DeviceProfile"], result.Data.Get("c8y_DeviceProfile").Raw) &&
				result.Data.Get("c8y_Filter.type").String() == spec.DeviceType
			if upToDate {
				action = ActionUnchanged
			} else {
				updateResult := s.Client.ManagedObjects.Update(ctx, result.Data.ID(), body)
				if updateResult.Err != nil {
					s.record(SectionDeviceProfiles, spec.Name, ActionFailed, "update", updateResult.Err)
					continue
				}
				action = ActionUpdated
			}
		}
		s.record(SectionDeviceProfiles, spec.Name, action, "", nil)
	}
	return nil
}

func escapeQueryValue(value string) string {
	return strings.ReplaceAll(value, "'", "''")
}

// profileRefURL resolves the url of a profile reference: an explicit url is
// used as-is, the sentinel values "-" and "none" disable the url entirely
// (no lookup, no url field on the entry), and an empty url falls back to the
// repository lookup.
func profileRefURL(explicit string, lookup func() (string, error)) (url string, include bool, err error) {
	switch explicit {
	case "-", "none":
		return "", false, nil
	case "":
		url, err = lookup()
		return url, err == nil, err
	default:
		return explicit, true, nil
	}
}

func (s *Syncer) buildProfileBody(ctx context.Context, spec DeviceProfileSpec) (map[string]any, error) {
	profile := map[string]any{}

	if spec.Firmware != nil {
		ref := spec.Firmware
		version, lookup, err := resolveVersion(ref.Version, ref.VersionSelector, ref.IncludePrereleases,
			func() ([]repositoryVersion, error) { return listFirmwareVersions(ctx, s.Client, ref.Name) },
			func() (string, error) { return lookupFirmwareVersionURL(ctx, s.Client, ref.Name, ref.Version) })
		if err != nil {
			return nil, fmt.Errorf("firmware %s (%s): %w", ref.Name, versionLabel(ref.Version, ref.VersionSelector), err)
		}
		url, include, err := profileRefURL(ref.URL, lookup)
		if err != nil {
			return nil, fmt.Errorf("firmware %s/%s: %w", ref.Name, version, err)
		}
		entry := map[string]any{
			"name":    ref.Name,
			"version": version,
		}
		if include {
			entry["url"] = url
		}
		profile["firmware"] = entry
	}

	if len(spec.Software) > 0 {
		software := make([]map[string]any, 0, len(spec.Software))
		for _, ref := range spec.Software {
			version, lookup, err := resolveVersion(ref.Version, ref.VersionSelector, ref.IncludePrereleases,
				func() ([]repositoryVersion, error) { return listSoftwareVersions(ctx, s.Client, ref.Name, ref.Type) },
				func() (string, error) {
					return lookupSoftwareVersionURL(ctx, s.Client, ref.Name, ref.Type, ref.Version)
				})
			if err != nil {
				return nil, fmt.Errorf("software %s (%s): %w", ref.Name, versionLabel(ref.Version, ref.VersionSelector), err)
			}
			url, include, err := profileRefURL(ref.URL, lookup)
			if err != nil {
				return nil, fmt.Errorf("software %s/%s: %w", ref.Name, version, err)
			}
			action := ref.Action
			if action == "" {
				action = "install"
			}
			entry := map[string]any{
				"name":    ref.Name,
				"version": version,
				"action":  action,
			}
			if include {
				entry["url"] = url
			}
			if ref.Type != "" {
				entry["softwareType"] = ref.Type
			}
			software = append(software, entry)
		}
		profile["software"] = software
	}

	if len(spec.Configuration) > 0 {
		configs := make([]map[string]any, 0, len(spec.Configuration))
		for _, ref := range spec.Configuration {
			url, include, err := profileRefURL(ref.URL, func() (string, error) {
				return lookupConfigurationURL(ctx, s.Client, ref.Name, ref.Type)
			})
			if err != nil {
				return nil, fmt.Errorf("configuration %s: %w", ref.Name, err)
			}
			entry := map[string]any{
				"name": ref.Name,
				"type": ref.Type,
			}
			if include {
				entry["url"] = url
			}
			configs = append(configs, entry)
		}
		profile["configuration"] = configs
	}

	// c8y_Filter is a mandatory fragment on device profiles; without a
	// device type restriction it is an empty map
	filter := map[string]any{}
	if spec.DeviceType != "" {
		filter["type"] = spec.DeviceType
	}

	body := map[string]any{
		"name":              spec.Name,
		"type":              "c8y_Profile",
		"c8y_DeviceProfile": profile,
		"c8y_Filter":        filter,
		SyncToolFragment:    syncMeta(),
	}
	return body, nil
}

func lookupFirmwareVersionURL(ctx context.Context, client *api.Client, name, version string) (string, error) {
	firmware := client.Repository.Firmware.Items.Get(ctx, firmwareitems.ByName(name), firmwareitems.GetOptions{})
	if firmware.Err != nil {
		return "", fmt.Errorf("firmware item not found: %w", firmware.Err)
	}

	versions := client.Repository.Firmware.Versions.List(ctx, firmwareversions.ListOptions{
		FirmwareID: firmware.Data.ID(),
		Version:    version,
		PaginationOptions: pagination.PaginationOptions{
			PageSize: 1,
		},
	})
	if versions.Err != nil {
		return "", versions.Err
	}
	for item := range versions.Data.Iter() {
		return item.Get("c8y_Firmware.url").String(), nil
	}
	return "", fmt.Errorf("version not found")
}

func lookupSoftwareVersionURL(ctx context.Context, client *api.Client, name, softwareType, version string) (string, error) {
	software := client.Repository.Software.Items.Get(ctx, softwareitems.ByName(name, softwareType), softwareitems.GetOptions{})
	if software.Err != nil {
		return "", fmt.Errorf("software item not found: %w", software.Err)
	}

	versions := client.Repository.Software.Versions.List(ctx, softwareversions.ListOptions{
		SoftwareID: software.Data.ID(),
		Version:    version,
		PaginationOptions: pagination.PaginationOptions{
			PageSize: 1,
		},
	})
	if versions.Err != nil {
		return "", versions.Err
	}
	for item := range versions.Data.Iter() {
		return item.Get("c8y_Software.url").String(), nil
	}
	return "", fmt.Errorf("version not found")
}

func lookupConfigurationURL(ctx context.Context, client *api.Client, name, configurationType string) (string, error) {
	result := client.Repository.Configuration.List(ctx, configuration.ListOptions{
		Name:              name,
		ConfigurationType: configurationType,
		PaginationOptions: pagination.PaginationOptions{
			PageSize: 1,
		},
	})
	if result.Err != nil {
		return "", result.Err
	}
	for item := range result.Data.Iter() {
		return item.Get("url").String(), nil
	}
	return "", fmt.Errorf("configuration item not found")
}
