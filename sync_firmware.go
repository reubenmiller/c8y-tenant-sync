package main

import (
	"context"
	"fmt"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/model"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/repository/firmware/firmwareitems"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/repository/firmware/firmwareversions"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/op"
)

// resolvedSource returns the firmware source. GitHub release assets are
// linked by URL unless the manifest sets github.linkOnly: false, so devices
// download the images from GitHub instead of from Cumulocity
func (spec FirmwareSpec) resolvedSource() Source {
	return spec.Source.withLinkOnlyDefault(true)
}

// SyncFirmware resolves each firmware source and uploads the images as
// firmware versions, creating the firmware items as needed.
func (s *Syncer) SyncFirmware(ctx context.Context, specs []FirmwareSpec) error {
	for index, spec := range specs {
		if spec.IsExplicit() {
			// A single version declared by name and version: no source to
			// resolve or parse
			info := &FirmwareInfo{Name: spec.Name, Version: spec.Version, URL: spec.URL}
			info.DeviceType = info.ExpandPlaceholders(spec.DeviceType)
			s.syncFirmwareItem(ctx, spec, spec.Name, []*FirmwareInfo{info})
			continue
		}

		files, ok := s.resolveSource(SectionFirmware, fmt.Sprintf("firmware[%d]", index), spec.resolvedSource())
		if !ok {
			continue
		}

		// Parse each file and group by firmware name
		groups := make(map[string][]*FirmwareInfo)
		for _, file := range files {
			info, err := ParseFirmwareFromFilename(file.Path, file.Filename, spec.VersionPattern)
			if err != nil {
				s.record(SectionFirmware, file.Filename, ActionFailed, "parse", err)
				continue
			}
			info.URL = file.URL

			if spec.Name != "" {
				info.Name = spec.Name
			}
			// Version precedence: manifest override > filename > source hint (release tag)
			if spec.Version != "" {
				info.Version = spec.Version
			} else if info.Version == "" {
				info.Version = file.VersionHint
			}

			if info.Name == "" {
				s.record(SectionFirmware, file.Filename, ActionFailed, "",
					fmt.Errorf("could not determine firmware name from filename (set 'name' in the manifest)"))
				continue
			}
			if info.Version == "" {
				s.record(SectionFirmware, file.Filename, ActionFailed, "",
					fmt.Errorf("could not determine version from filename (set 'version' or 'versionPattern' in the manifest)"))
				continue
			}

			// deviceType may contain placeholders derived from the artifact,
			// e.g. "linux-{name}"
			info.DeviceType = info.ExpandPlaceholders(spec.DeviceType)

			groups[info.Name] = append(groups[info.Name], info)
		}

		for name, infos := range groups {
			s.syncFirmwareItem(ctx, spec, name, infos)
		}
	}
	return nil
}

func (s *Syncer) syncFirmwareItem(ctx context.Context, spec FirmwareSpec, name string, infos []*FirmwareInfo) {
	if s.DryRun {
		detail := fmt.Sprintf("%d version(s)", len(infos))
		if infos[0].DeviceType != "" {
			detail += fmt.Sprintf(", deviceType: %s", infos[0].DeviceType)
		}
		s.record(SectionFirmware, name, ActionPlanned, detail, nil)
		for _, info := range infos {
			s.record(SectionFirmware, fmt.Sprintf("%s %s", name, info.Version), ActionPlanned, firmwareDetail(info), nil)
		}
		return
	}

	// The deviceType is expanded per artifact; the firmware item carries the
	// one from the first artifact of the group (placeholder templates should
	// only use {name} so all versions of an item agree)
	deviceType := infos[0].DeviceType

	// The c8y_TenantSync fragment is an annotation: written alongside real
	// changes, but never a reason to update by itself. So is the generated
	// description used without one in the manifest, so an existing item keeps
	// its own description unless its device type changes.
	annotations := []model.Fragment{model.Frag(SyncToolFragment, syncMeta())}
	if spec.Description == "" {
		annotations = append(annotations, model.Frag("description", fmt.Sprintf("Firmware: %s", name)))
	}
	itemResult := s.Client.Repository.Firmware.Items.UpsertByName(ctx, firmwareitems.CreateOptions{
		Name:        name,
		Description: spec.Description,
		DeviceType:  deviceType,
		Annotations: annotations,
	})
	if itemResult.Err != nil {
		s.record(SectionFirmware, name, ActionFailed, "ensure firmware item", itemResult.Err)
		return
	}
	firmwareID := itemResult.Data.ID()
	s.record(SectionFirmware, name, actionFromResult(itemResult.Status, itemResult.Meta), "", nil)

	for _, info := range infos {
		item := fmt.Sprintf("%s %s", name, info.Version)

		createOpts := firmwareversions.CreateVersionOptions{
			FirmwareID: firmwareID,
			Version:    info.Version,
		}
		if info.URL != "" {
			createOpts.URL = info.URL
		} else if info.FilePath != "" {
			// Without a file or url (explicit entries), the version is created
			// with an empty url
			createOpts.File = firmwareversions.UploadFileOptions{
				Name:        info.Filename,
				ContentType: detectContentType(info.Filename),
				FilePath:    info.FilePath,
			}
		}

		var result op.Result[jsonmodels.FirmwareVersion]
		if s.Replace {
			result = s.Client.Repository.Firmware.Versions.UpsertByVersion(ctx, createOpts)
		} else {
			result = s.Client.Repository.Firmware.Versions.GetOrCreateVersion(ctx, createOpts)
			// An existing version is replaced when its binary source changed,
			// e.g. github.linkOnly switched between linking and uploading
			if result.Err == nil && existingFound(result.Meta) &&
				binarySourceChanged(result.Data.URL(), createOpts.URL, createOpts.File.FilePath != "") {
				result = s.Client.Repository.Firmware.Versions.UpsertByVersion(ctx, createOpts)
			}
		}
		if result.Err != nil {
			s.record(SectionFirmware, item, ActionFailed, firmwareDetail(info), result.Err)
			continue
		}
		s.record(SectionFirmware, item, actionFromResult(result.Status, result.Meta), firmwareDetail(info), nil)
	}
}

// firmwareDetail describes where a firmware version comes from: an uploaded
// file or an external link
func firmwareDetail(info *FirmwareInfo) string {
	if info.URL != "" {
		return "link → " + info.URL
	}
	if info.FilePath == "" && info.Filename == "" {
		return "no binary (empty url)"
	}
	return info.Filename
}
