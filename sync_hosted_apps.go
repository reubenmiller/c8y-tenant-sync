package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/applications"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/op"
)

// archiveVersionPattern matches the version in a web application archive
// name, e.g. devicemanagement-1025.15.3.zip
var archiveVersionPattern = regexp.MustCompile(`(\d+(?:\.\d+)+(?:-[0-9A-Za-z.]+)?)\.zip$`)

// archiveVersion returns the version of a resolved web application archive:
// the version in the filename or, when the filename has none, the version of
// the source (e.g. the GitHub release tag)
func archiveVersion(file ResolvedFile) string {
	if match := archiveVersionPattern.FindStringSubmatch(file.Filename); match != nil {
		return match[1]
	}
	return strings.TrimPrefix(file.VersionHint, "v")
}

// ensureHostedApplication keeps a tenant-owned web application at the version
// of its source. Only an application owned by the tenant running the sync
// counts as existing: a built-in application of the same name owned by
// another tenant (e.g. devicemanagement owned by "management") is left alone
// and a tenant-owned copy with the same name and context path is created,
// which then takes the place of the subscribed one for the owner tenant.
//
// The source is listed first without downloading. The archive is only
// downloaded and uploaded when the application is new, its manifest.version
// differs from the source version, or with --replace. When no version can be
// read from the source, an existing application is only re-uploaded with
// --replace.
func (s *Syncer) ensureHostedApplication(ctx context.Context, spec ApplicationSpec) (string, bool) {
	return s.ensureAppSelfLink(spec.Name, func() (string, bool) {
		return s.createHostedApplication(ctx, spec)
	})
}

// createHostedApplication is ensureHostedApplication for an application
// which is not in the cache yet
func (s *Syncer) createHostedApplication(ctx context.Context, spec ApplicationSpec) (string, bool) {
	owner := s.baseTenant(ctx)
	if owner == "" {
		s.record(SectionApplications, spec.Name, ActionFailed, "lookup",
			fmt.Errorf("could not read the tenant running the sync (the owner of the web application)"))
		return "", false
	}
	s.setAppOwner(spec.Name, owner)
	return s.ensureOwnedHostedApplication(ctx, spec, owner, spec.Name)
}

// ManagementTenant owns the built-in applications which every tenant uses
const ManagementTenant = "management"

// errManagementOwned is the error for a web application which would be
// changed in the management tenant, which owns the built-in applications
// used by every tenant of the platform
func errManagementOwned(name string) error {
	return fmt.Errorf("the web application %q would be owned by the %s tenant, which owns the built-in applications used by every tenant of the platform: set owner: target to give each target tenant its own copy instead", name, ManagementTenant)
}

// ensureOwnedHostedApplication keeps the web application owned by the owner
// tenant (the tenant of ctx) at the version of its source. The self link is
// cached under cacheKey.
func (s *Syncer) ensureOwnedHostedApplication(ctx context.Context, spec ApplicationSpec, owner, cacheKey string) (string, bool) {
	if owner == ManagementTenant {
		s.record(SectionApplications, spec.Name, ActionFailed, "", errManagementOwned(spec.Name))
		return "", false
	}

	own, foreign, err := s.hostedApplicationsByName(ctx, spec.Name, owner)
	if err != nil {
		s.record(SectionApplications, spec.Name, ActionFailed, "lookup", err)
		return "", false
	}

	// An application found only under a previous name is renamed, so a
	// rename does not create a second application
	previous, previousNames, err := s.previousHostedApplications(ctx, spec, owner)
	if err != nil {
		s.record(SectionApplications, spec.Name, ActionFailed, "lookup", err)
		return "", false
	}
	renamedFrom := ""
	switch {
	case own != nil && len(previous) > 0:
		s.record(SectionApplications, spec.Name, ActionFailed, "",
			fmt.Errorf("ambiguous web application: applications named %q and %s (renamedFrom) both exist; delete the application which is no longer needed, or remove renamedFrom to keep both", spec.Name, quoteJoin(previousNames)))
		return "", false
	case len(previous) > 1:
		s.record(SectionApplications, spec.Name, ActionFailed, "",
			fmt.Errorf("ambiguous web application: applications named %s (renamedFrom) all exist; delete all but the one to rename", quoteJoin(previousNames)))
		return "", false
	case len(previous) == 1:
		own = previous[0]
		renamedFrom = previousNames[0]
	}

	var desiredVersion string
	var parent *jsonmodels.Application
	if spec.Source.Parent != nil {
		// The version of the application to clone is read without copying
		// its binary
		parent, err = s.parentApplication(ctx, spec, owner, foreign)
		if err != nil {
			s.record(SectionApplications, spec.Name, ActionFailed, "", err)
			return "", false
		}
		desiredVersion = parent.Get("manifest.version").String()
	} else {
		// List the source without downloading to read the version
		probe := *s.Resolver
		probe.SkipDownload = true
		listed, err := probe.Resolve(*spec.Source)
		if err != nil {
			s.recordSourceError(spec, err)
			return "", false
		}
		if len(listed) != 1 {
			s.record(SectionApplications, spec.Name, ActionFailed, "",
				fmt.Errorf("application source must resolve to exactly one file, got %d (narrow it down with github.assets or github.tags)", len(listed)))
			return "", false
		}
		desiredVersion = archiveVersion(listed[0])
	}

	// The copy inherits the description of the application it replaces,
	// or else of the application it is cloned from
	inheritFrom := foreign
	if inheritFrom == nil {
		inheritFrom = parent
	}
	description := desiredDescription(spec, inheritFrom)
	changeNote := ""
	currentVersion := ""
	if own != nil {
		// Rename the application and keep an explicit key and context path
		// in sync
		if body, changes := applicationIdentityChanges(spec, own, renamedFrom); len(body) > 0 {
			if err := s.Client.Applications.Update(ctx, own.ID(), body).Err; err != nil {
				s.record(SectionApplications, spec.Name, ActionFailed, "update name, key or context path", err)
				return "", false
			}
			changeNote = strings.Join(changes, "; ")
			if renamedFrom != "" {
				s.setAppRename(cacheKey, renamedFrom)
			}
		}

		// An explicit description is kept in sync; an inherited one only
		// fills in a missing description
		current := own.Get("description").String()
		if description != "" && description != current && (spec.Description != "" || current == "") {
			if err := s.setDescription(ctx, own.ID(), description); err != nil {
				s.record(SectionApplications, spec.Name, ActionFailed, "update description", err)
				return "", false
			}
			changeNote = joinNotes(changeNote, describeDescription(spec, inheritFrom))
		}

		currentVersion = own.Get("manifest.version").String()
		upToDate := desiredVersion != "" && desiredVersion == currentVersion
		unknown := desiredVersion == ""
		if !s.Replace && (upToDate || unknown) {
			detail := "version " + currentVersion + " already active"
			if unknown {
				detail = "binary upload skipped (no version in the source; use --replace to re-upload)"
			}
			action := ActionUnchanged
			if changeNote != "" {
				action = ActionUpdated
				detail = changeNote + "; " + detail
			}

			// Binaries are otherwise only rotated after an upload, so also
			// delete leftovers (e.g. after lowering keepBinaries) here
			if spec.KeepBinaries > 0 {
				rotate := s.Client.Applications.RotateBinaries(ctx, own.ID(), applications.RotateBinariesOptions{
					Keep:            spec.KeepBinaries,
					ActiveVersionID: own.Get("activeVersionId").String(),
				})
				if deleted, _ := rotate.Meta["deletedBinaries"].([]string); len(deleted) > 0 {
					action = ActionUpdated
					detail += fmt.Sprintf("; deleted %d old binaries", len(deleted))
				}
				if rotate.Err != nil {
					s.record(SectionApplications, spec.Name, ActionFailed, detail+"; delete old binaries", rotate.Err)
					return s.cacheAppSelfLink(cacheKey, own.Self()), true
				}
			}
			s.record(SectionApplications, spec.Name, action, detail, nil)
			return s.cacheAppSelfLink(cacheKey, own.Self()), true
		}
	}

	var files []ResolvedFile
	if parent != nil {
		file, cleanupErr, err := s.cloneParentArchive(ctx, spec, parent)
		if cleanupErr != nil {
			// The leftover clone would make the next clone fail
			defer s.record(SectionApplications, spec.Name, ActionFailed, "clean up", cleanupErr)
		}
		if err != nil {
			s.record(SectionApplications, spec.Name, ActionFailed, "copy the application of tenant "+parent.Get("owner.tenant.id").String(), err)
			return "", false
		}
		files = []ResolvedFile{file}
	} else {
		var ok bool
		files, ok = s.resolveSource(SectionApplications, spec.Name, *spec.Source)
		if !ok {
			return "", false
		}
	}
	if len(files) != 1 || files[0].Path == "" {
		s.record(SectionApplications, spec.Name, ActionFailed, "",
			fmt.Errorf("application source must provide exactly one local file (url/linkOnly sources are not supported for application binaries)"))
		return "", false
	}

	key := spec.Key
	if key == "" {
		key = spec.Name + "-application-key"
		if foreign != nil {
			// The key of the built-in application is taken
			key = owner + "-" + key
		}
	}

	// Create the application owned by the tenant when missing, upload the
	// archive as a new binary, activate it and delete the oldest binaries
	// beyond keepBinaries (never the active or the uploaded one)
	result := s.Client.Applications.DeployHosted(ctx, applications.DeployHostedOptions{
		Path:         files[0].Path,
		Name:         spec.Name,
		Key:          key,
		ContextPath:  spec.ContextPath,
		Owner:        owner,
		KeepBinaries: spec.KeepBinaries,
	})
	created, _ := result.Meta["created"].(bool)
	if result.Err != nil && result.Status != op.StatusPartial {
		s.record(SectionApplications, spec.Name, ActionFailed, "deploy web application", result.Err)
		return "", false
	}

	if created && description != "" {
		if err := s.setDescription(ctx, result.Data.ID(), description); err != nil {
			s.record(SectionApplications, spec.Name, ActionFailed, "update description", err)
			return "", false
		}
		changeNote = describeDescription(spec, inheritFrom)
	}

	detail := ""
	switch {
	case created && foreign != nil:
		detail = fmt.Sprintf("created tenant-owned copy (in place of the application of tenant %s) and uploaded %s", foreign.Get("owner.tenant.id").String(), files[0].Filename)
	case created:
		detail = "created and uploaded " + files[0].Filename
	case desiredVersion != "" && desiredVersion != currentVersion:
		from := currentVersion
		if from == "" {
			from = "unknown"
		}
		detail = fmt.Sprintf("version %s -> %s (uploaded %s)", from, desiredVersion, files[0].Filename)
	default:
		detail = "re-uploaded " + files[0].Filename
	}
	if parent != nil {
		detail += "; copied from the application of tenant " + parent.Get("owner.tenant.id").String()
	}
	if changeNote != "" {
		detail += "; " + changeNote
	}
	if deleted, _ := result.Meta["deletedBinaries"].([]string); len(deleted) > 0 {
		detail += fmt.Sprintf("; deleted %d old binaries", len(deleted))
	}
	action := ActionUpdated
	if created {
		action = ActionCreated
	}
	if result.Err != nil {
		// Deployed, but the old binaries could not all be deleted
		s.record(SectionApplications, spec.Name, ActionFailed, detail, result.Err)
	} else {
		s.record(SectionApplications, spec.Name, action, detail, nil)
	}
	return s.cacheAppSelfLink(cacheKey, result.Data.Self()), true
}

// desiredDescription is the description of the application: the one in the
// manifest or, by default, the description of the application of the same
// name owned by another tenant which the tenant-owned copy replaces
func desiredDescription(spec ApplicationSpec, foreign *jsonmodels.Application) string {
	if spec.Description != "" {
		return spec.Description
	}
	if foreign != nil {
		return foreign.Get("description").String()
	}
	return ""
}

// describeDescription is the result detail of a description update
func describeDescription(spec ApplicationSpec, foreign *jsonmodels.Application) string {
	if spec.Description == "" && foreign != nil {
		return "description inherited from the application of tenant " + foreign.Get("owner.tenant.id").String()
	}
	return "description updated"
}

// joinNotes joins the non-empty notes of a result detail
func joinNotes(notes ...string) string {
	var out []string
	for _, note := range notes {
		if note != "" {
			out = append(out, note)
		}
	}
	return strings.Join(out, "; ")
}

// previousHostedApplications returns the web applications owned by the owner
// tenant under a previous name of the entry (renamedFrom), and those names
func (s *Syncer) previousHostedApplications(ctx context.Context, spec ApplicationSpec, owner string) ([]*jsonmodels.Application, []string, error) {
	var found []*jsonmodels.Application
	var names []string
	for _, name := range spec.RenamedFrom {
		if name == spec.Name || slices.Contains(names, name) {
			continue
		}
		app, _, err := s.hostedApplicationsByName(ctx, name, owner)
		if err != nil {
			return nil, nil, err
		}
		if app != nil {
			found = append(found, app)
			names = append(names, name)
		}
	}
	return found, names, nil
}

// applicationIdentityChanges returns the update which renames an existing
// web application found under a previous name and sets the key and context
// path of the entry when they are set and differ, together with a
// description of each change. Nothing is changed for a key or context path
// which the entry leaves out.
func applicationIdentityChanges(spec ApplicationSpec, app *jsonmodels.Application, renamedFrom string) (map[string]any, []string) {
	body := map[string]any{}
	var changes []string
	if renamedFrom != "" {
		body["name"] = spec.Name
		changes = append(changes, fmt.Sprintf("renamed from %q", renamedFrom))
	}
	if current := app.Get("key").String(); spec.Key != "" && spec.Key != current {
		body["key"] = spec.Key
		changes = append(changes, fmt.Sprintf("key %q -> %q", current, spec.Key))
	}
	if current := app.Get("contextPath").String(); spec.ContextPath != "" && spec.ContextPath != current {
		body["contextPath"] = spec.ContextPath
		changes = append(changes, fmt.Sprintf("context path %q -> %q", current, spec.ContextPath))
	}
	return body, changes
}

// plannedApplicationIdentity is the part of a dry-run detail which describes
// the rename of an application found only under a previous name
func plannedApplicationIdentity(spec ApplicationSpec) string {
	detail := ""
	if spec.Source != nil && spec.Source.Parent != nil {
		name := spec.Source.Parent.Name
		if name == "" {
			name = spec.Name
		}
		detail = fmt.Sprintf("; the source is a clone of the application %q which the tenant uses (source.parent)", name)
	}
	if len(spec.RenamedFrom) == 0 {
		return detail
	}
	return detail + "; rename from " + quoteJoin(spec.RenamedFrom) + " when found only under a previous name"
}

// setDescription sets the description of an application
func (s *Syncer) setDescription(ctx context.Context, id, description string) error {
	return s.Client.Applications.Update(ctx, id, map[string]any{"description": description}).Err
}

// recordSourceError records a failed source resolution (skipped for optional
// sources with nothing to do)
func (s *Syncer) recordSourceError(spec ApplicationSpec, err error) {
	if spec.Source.Optional && errors.Is(err, ErrNothingToDo) {
		s.record(SectionApplications, spec.Name, ActionSkipped, err.Error(), nil)
		return
	}
	s.record(SectionApplications, spec.Name, ActionFailed, "resolve source", err)
}

// hostedApplicationsByName returns the HOSTED application of the given name
// owned by the owner tenant (nil if none) and any other HOSTED application of
// that name visible to the tenant (e.g. a built-in one owned by "management")
func (s *Syncer) hostedApplicationsByName(ctx context.Context, name, owner string) (own, foreign *jsonmodels.Application, err error) {
	return s.applicationsByName(ctx, name, "HOSTED", owner)
}

// applicationsByName returns the application of the given name and type
// (any type when empty) owned by the owner tenant (nil if none) and any other
// application of that name visible to the tenant. Several tenants can publish
// an application of the same name (e.g. a MARKET microservice), so the owner
// decides which one is meant.
func (s *Syncer) applicationsByName(ctx context.Context, name, appType, owner string) (own, foreign *jsonmodels.Application, err error) {
	result := s.Client.Applications.List(ctx, applications.ListOptions{
		Name:              name,
		Type:              appType,
		PaginationOptions: pagination.PaginationOptions{PageSize: 100},
	})
	for app, err := range result.Items() {
		if err != nil {
			return nil, nil, err
		}
		if app.Name() != name {
			continue
		}
		app := app
		if owner != "" && app.Get("owner.tenant.id").String() == owner {
			if own == nil {
				own = &app
			}
		} else if foreign == nil {
			foreign = &app
		}
	}
	return own, foreign, nil
}

// applicationRef is the reference of the application of the given name and
// type which the tenant owns or is subscribed to (the applications it may
// subscribe to other tenants, as listed by /applicationsByTenant), preferring
// the one it owns. Another tenant may publish an application of the same
// name (e.g. a MARKET microservice), which a plain lookup by name can return.
// It falls back to the name, so the lookup reports a missing application as
// before.
func (s *Syncer) applicationRef(ctx context.Context, name, appType, tenant string) string {
	if tenant == "" {
		return s.Client.Applications.ByName(name, appType)
	}
	result := s.Client.Applications.List(ctx, applications.ListOptions{
		Name:              name,
		Type:              appType,
		Tenant:            tenant,
		PaginationOptions: pagination.PaginationOptions{PageSize: 100},
	})
	var first string
	for app, err := range result.Items() {
		if err != nil {
			break
		}
		// Also filter by type on the client, so the lookup does not depend
		// on the server applying the type filter together with tenant
		if app.Name() != name || (appType != "" && !strings.EqualFold(app.Get("type").String(), appType)) {
			continue
		}
		if app.Get("owner.tenant.id").String() == tenant {
			return app.ID()
		}
		if first == "" {
			first = app.ID()
		}
	}
	if first != "" {
		return first
	}
	return s.Client.Applications.ByName(name, appType)
}
