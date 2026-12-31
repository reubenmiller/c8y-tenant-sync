package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/applications"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/core"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/inventory/managedobjects"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/currenttenant"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/tenantoptions"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/op"
)

// SyncTenantOptions ensures each tenant option exists with the desired value.
// Values given as valueFrom references are resolved against the tenant first.
func (s *Syncer) SyncTenantOptions(ctx context.Context, specs []TenantOptionSpec) error {
	for _, spec := range specs {
		item := fmt.Sprintf("%s/%s", spec.Category, spec.Key)

		if s.DryRun {
			detail := "set value"
			if spec.ValueFrom != nil {
				detail = "set value (resolved by lookup at apply time)"
			}
			s.record(SectionTenantOptions, item, ActionPlanned, detail, nil)
			continue
		}

		value := spec.Value
		if spec.ValueFrom != nil {
			resolved, err := s.resolveOptionValue(ctx, spec.ValueFrom)
			if err != nil {
				s.record(SectionTenantOptions, item, ActionFailed, "resolve valueFrom", err)
				continue
			}
			value = resolved
		}

		existing := s.Client.Tenants.Options.Get(ctx, tenantoptions.GetOptions{
			Category: spec.Category,
			Key:      spec.Key,
		})

		switch {
		case existing.Err == nil && existing.Data.Value() == value:
			s.record(SectionTenantOptions, item, ActionUnchanged, "", nil)
		case existing.Err == nil:
			result := s.Client.Tenants.Options.Update(ctx, tenantoptions.UpdateOptions{
				Category: spec.Category,
				Key:      spec.Key,
				Body:     map[string]any{"value": value},
			})
			s.record(SectionTenantOptions, item, ActionUpdated, "", result.Err)
		default:
			// Not found (or not readable, e.g. password options): create it
			result := s.Client.Tenants.Options.Create(ctx, map[string]any{
				"category": spec.Category,
				"key":      spec.Key,
				"value":    value,
			})
			s.record(SectionTenantOptions, item, ActionCreated, "", result.Err)
		}
	}
	return nil
}

// resolveOptionValue resolves a valueFrom reference to its value
func (s *Syncer) resolveOptionValue(ctx context.Context, ref *TenantOptionValueFrom) (string, error) {
	switch {
	case ref.Application != "":
		id, err := s.Client.Applications.ResolveID(ctx, s.Client.Applications.ByName(ref.Application, ""), nil)
		if err != nil {
			return "", fmt.Errorf("application %q: %w", ref.Application, err)
		}
		return id, nil
	case ref.Device != "":
		query := fmt.Sprintf("has(c8y_IsDevice) and name eq '%s'", escapeQueryValue(ref.Device))
		result := s.Client.ManagedObjects.List(ctx, managedobjects.ListOptions{
			Query: query,
			PaginationOptions: pagination.PaginationOptions{
				PageSize: 1,
			},
		})
		if result.Err != nil {
			return "", fmt.Errorf("device %q: %w", ref.Device, result.Err)
		}
		for item := range result.Data.Iter() {
			return jsonmodels.NewManagedObject(item.Bytes()).ID(), nil
		}
		return "", fmt.Errorf("device %q: not found", ref.Device)
	default:
		return "", fmt.Errorf("valueFrom reference is empty")
	}
}

// SyncFeatures enables/disables feature toggles for the target tenant. The
// current tenant is managed via the regular features API; other tenants via
// the per-tenant overrides API (which requires management tenant credentials,
// so the call is made with the base credentials rather than the target's).
func (s *Syncer) SyncFeatures(ctx context.Context, specs []FeatureSpec) error {
	for _, spec := range specs {
		desired := "enabled"
		if !spec.IsEnabled() {
			desired = "disabled"
		}

		if s.DryRun {
			s.record(SectionFeatures, spec.Key, ActionPlanned, desired, nil)
			continue
		}

		if s.activeTarget == nil || s.activeTarget.Current {
			existing := s.Client.Features.Get(ctx, spec.Key)
			if existing.Err == nil && existing.Data.Active() == spec.IsEnabled() {
				s.record(SectionFeatures, spec.Key, ActionUnchanged, desired, nil)
				continue
			}

			var err error
			if spec.IsEnabled() {
				err = s.Client.Features.Enable(ctx, spec.Key).Err
			} else {
				err = s.Client.Features.Disable(ctx, spec.Key).Err
			}
			s.record(SectionFeatures, spec.Key, ActionUpdated, desired, err)
			continue
		}

		tenantID := s.activeTarget.TenantID
		if active, known := s.featureOverride(ctx, spec.Key, tenantID); known && active == spec.IsEnabled() {
			s.record(SectionFeatures, spec.Key, ActionUnchanged, desired, nil)
			continue
		}
		result := s.Client.Features.Tenants.SetForTenant(ctx, spec.Key, tenantID, spec.IsEnabled())
		s.record(SectionFeatures, spec.Key, ActionUpdated, desired, result.Err)
	}
	return nil
}

// featureOverride looks up the per-tenant override state of a feature toggle.
// The override list is fetched once per key and cached for the whole run; an
// unknown state (no override set, or the list not being readable) simply
// means the toggle is written without change detection.
func (s *Syncer) featureOverride(ctx context.Context, key, tenantID string) (active bool, known bool) {
	// Targets which need the list at the same time wait for one read
	var states map[string]bool
	st := s.state()
	st.once("featureOverrides\x00"+key, func() bool {
		var ok bool
		states, ok = st.root.featureOverrides[key]
		return ok
	}, func() {
		states = make(map[string]bool)
		result := s.Client.Features.Tenants.List(ctx, key)
		if result.Err == nil {
			for item, err := range result.Items() {
				if err != nil {
					break
				}
				states[item.TenantId()] = item.Active()
			}
		}
		s.locked(func(root *Syncer) {
			if root.featureOverrides == nil {
				root.featureOverrides = make(map[string]map[string]bool)
			}
			root.featureOverrides[key] = states
		})
	})
	active, known = states[tenantID]
	return active, known
}

// appEntry is a microservice or web application entry of the manifest, in the
// shape shared by the subscription logic
type appEntry struct {
	section    string
	name       string
	appType    string // lookup filter: MICROSERVICE, HOSTED or "" (any)
	subscribed bool
	key        string
	context    string
	source     *Source

	// manifest overrides the cumulocity.json of a microservice source
	manifest *MicroserviceManifestSpec

	// keepBinaries is the number of binaries of a microservice with a
	// source to keep (0 keeps all)
	keepBinaries int

	// wait declares how an uploaded microservice binary is waited for
	// (nil: the default of the run)
	wait *MicroserviceWaitSpec

	// hosted is the web application entry when it has a source: it is kept
	// as a tenant-owned copy at the version of the source
	hosted *ApplicationSpec
}

func microserviceEntry(spec MicroserviceSpec) appEntry {
	return appEntry{
		section:    SectionMicroservices,
		name:       spec.Name,
		appType:    "MICROSERVICE",
		subscribed: spec.IsSubscribed(),
		key:        spec.Key,
		context:    spec.ContextPath,
		source:     spec.Source,
		manifest:   spec.Manifest,

		keepBinaries: spec.KeepBinaries,
		wait:         spec.Wait,
	}
}

func applicationEntry(spec ApplicationSpec) appEntry {
	entry := appEntry{
		section:    SectionApplications,
		name:       spec.Name,
		subscribed: spec.IsSubscribed(),
		key:        spec.Key,
		context:    spec.ContextPath,
		source:     spec.Source,
	}
	if spec.Source != nil {
		entry.appType = "HOSTED"
		hosted := spec
		entry.hosted = &hosted
	}
	return entry
}

// SyncMicroservices ensures microservices exist (creating and uploading their
// binary from a source when one is given) and subscribes them to the target
// tenant, or unsubscribes them when subscribed: false
func (s *Syncer) SyncMicroservices(ctx context.Context, specs []MicroserviceSpec) error {
	entries := make([]appEntry, 0, len(specs))
	for _, spec := range specs {
		if s.activeTarget != nil && s.retry.isFinal(s.activeTarget.Label(), SectionMicroservices, spec.Name) {
			// It didn't become ready in an earlier attempt of the run
			continue
		}
		entries = append(entries, microserviceEntry(spec))
	}
	return s.syncSubscriptions(ctx, entries)
}

// SyncApplications keeps web applications with a source at the version of
// the source, subscribes the applications to the target tenant (or
// unsubscribes them when subscribed: false) and installs their extensions
func (s *Syncer) SyncApplications(ctx context.Context, specs []ApplicationSpec) error {
	return s.SyncApplicationsIn(ctx, ctx, specs)
}

// SyncApplicationsIn is SyncApplications for one target tenant: ctx carries
// the credentials of the target tenant (used for the applications with
// owner: target) and baseCtx those of the tenant running the sync.
func (s *Syncer) SyncApplicationsIn(ctx, baseCtx context.Context, specs []ApplicationSpec) error {
	var shared, targetOwned []ApplicationSpec
	for _, spec := range specs {
		// An unsubscription is done from the tenant running the sync, as
		// for any other application
		if spec.TargetOwned() && spec.IsSubscribed() {
			targetOwned = append(targetOwned, spec)
		} else {
			shared = append(shared, spec)
		}
	}

	entries := make([]appEntry, 0, len(shared))
	for _, spec := range shared {
		entries = append(entries, applicationEntry(spec))
	}
	if err := s.syncSubscriptions(baseCtx, entries); err != nil {
		return err
	}
	for _, spec := range shared {
		if !spec.Extensions.IsZero() {
			s.syncApplicationExtensions(baseCtx, spec)
		}
	}
	return s.syncTargetOwnedApplications(ctx, targetOwned)
}

// syncSubscriptions ensures the applications exist (creating and uploading
// their binary from a source when one is given) and subscribes them to the
// target tenant, or unsubscribes them when subscribed: false. Subscriptions
// address the target tenant by ID, so the calls run with the base
// credentials.
func (s *Syncer) syncSubscriptions(ctx context.Context, entries []appEntry) error {
	if len(entries) == 0 {
		return nil
	}

	if s.DryRun {
		for _, entry := range entries {
			detail := "subscribe"
			if !entry.subscribed {
				detail = "unsubscribe"
			} else if entry.hosted != nil {
				detail = "create tenant-owned copy if missing, upload the source when its version differs, then subscribe"
			} else if entry.source != nil && entry.manifest != nil {
				detail = "create/upload if missing or its manifest differs from the shipped manifest plus the overrides, then subscribe"
			} else if entry.source != nil {
				detail = "create/upload if missing, then subscribe"
			}
			if entry.subscribed && entry.hosted != nil {
				detail += plannedApplicationIdentity(*entry.hosted)
			}
			if entry.subscribed && entry.hosted == nil && entry.source != nil && entry.keepBinaries > 0 {
				detail += fmt.Sprintf("; keep the newest %d binaries", entry.keepBinaries)
			}
			if entry.subscribed && entry.hosted == nil && entry.source != nil {
				detail += s.plannedWait(entry)
			}
			s.record(entry.section, entry.name, ActionPlanned, detail, nil)
		}
		return nil
	}

	tenantID := ""
	current := s.activeTarget == nil || s.activeTarget.Current
	if s.activeTarget != nil {
		tenantID = s.activeTarget.TenantID
	}
	if base := s.knownBaseTenant(); tenantID == "" && current && base != "" {
		// Already read by an earlier section (microservices before
		// applications) together with its subscriptions
		if _, ok := s.cachedSubscriptions(base); ok {
			tenantID = base
		}
	}
	if tenantID == "" {
		// No targets configured: the target is the current tenant
		tenant := s.Client.Tenants.Current.Get(ctx, currenttenant.GetOptions{})
		if tenant.Err != nil {
			return fmt.Errorf("failed to get current tenant: %w", tenant.Err)
		}
		tenantID = tenant.Data.Name()
		if current {
			s.setBaseTenant(tenantID)
		}
		if current {
			// The current tenant response also lists its subscriptions
			s.cacheSubscriptions(tenantID, subscriptionsFromCurrentTenant(tenant.Data.Get("applications.references").Array()))
		}
		if s.activeTarget != nil {
			s.activeTarget.TenantID = tenantID
		}
	}

	// The current subscriptions, so subscribed applications are not
	// subscribed again (which the owner tenant may deny)
	subs, known := s.tenantSubscriptions(ctx, tenantID, current)

	for _, entry := range entries {
		subscribed, isSubscribed := subs.find(entry.name, entry.appType)
		if !entry.subscribed {
			if known && !isSubscribed {
				s.record(entry.section, entry.name, ActionUnchanged, "not subscribed", nil)
				continue
			}
			s.unsubscribeApplication(ctx, entry, tenantID, subscribed.OwnerTenant)
			continue
		}

		// Applications without a source need no further work when they are
		// subscribed. With a source, the binary is still created/uploaded
		if known && isSubscribed && entry.source == nil {
			s.record(entry.section, entry.name, ActionUnchanged, "already subscribed", nil)
			continue
		}

		selfLink, ok := s.ensureApplication(ctx, entry)
		if !ok {
			continue
		}
		if entry.hosted != nil {
			// Only a subscription to the tenant-owned copy counts, not one to
			// a built-in application of the same name
			owner := s.appOwner(entry.name)
			isSubscribed = isSubscribed && subscribed.OwnerTenant == owner
			if !isSubscribed {
				_, isSubscribed = subs.findOwned(entry.name, entry.appType, owner)
			}
			if previous := s.appRename(entry.name); !isSubscribed && previous != "" {
				// The subscriptions were read before the application was
				// renamed in this run
				_, isSubscribed = subs.findOwned(previous, entry.appType, owner)
			}
		}
		if known && isSubscribed {
			s.record(entry.section, entry.name, ActionUnchanged, "already subscribed", nil)
			s.startWait(ctx, entry.name)
			continue
		}

		result := s.Client.Applications.Subscribe(ctx, tenantID, selfLink)
		if result.Err != nil {
			if detail, skip := s.foreignOwnerSkip(ctx, result.Err, s.appOwner(entry.name), tenantID, "subscribe"); skip {
				s.record(entry.section, entry.name, ActionSkipped, detail, nil)
				continue
			}
			s.record(entry.section, entry.name, ActionFailed, "subscribe", subscriptionErrorHint(result.Err, tenantID))
			continue
		}

		// A 409 conflict means the tenant is already subscribed
		if result.Status == op.StatusDuplicate || result.HTTPStatus == http.StatusConflict {
			s.record(entry.section, entry.name, ActionUnchanged, "already subscribed", nil)
		} else {
			s.record(entry.section, entry.name, ActionUpdated, "subscribed", nil)
		}
		// A microservice runs once it is subscribed, so an uploaded binary
		// is waited for from here on
		s.startWait(ctx, entry.name)
	}
	return nil
}

// unsubscribeApplication removes the application subscription from the target
// tenant. A missing application or subscription both count as the desired
// state being reached.
func (s *Syncer) unsubscribeApplication(ctx context.Context, entry appEntry, tenantID, owner string) {
	preferred := owner
	if preferred == "" {
		preferred = s.baseTenant(ctx)
	}
	result := s.Client.Applications.Unsubscribe(ctx, tenantID, s.applicationRef(ctx, entry.name, entry.appType, preferred))
	if result.Err != nil {
		if detail, skip := s.foreignOwnerSkip(ctx, result.Err, owner, tenantID, "unsubscribe"); skip {
			s.record(entry.section, entry.name, ActionSkipped, detail, nil)
			return
		}
		s.record(entry.section, entry.name, ActionFailed, "unsubscribe", subscriptionErrorHint(result.Err, tenantID))
		return
	}
	if result.Status == op.StatusSkipped {
		// Application not found, or not subscribed (404)
		s.record(entry.section, entry.name, ActionUnchanged, "not subscribed", nil)
		return
	}
	s.record(entry.section, entry.name, ActionUpdated, "unsubscribed", nil)
}

// subscriptionErrorHint augments 403 errors from (un)subscribe calls, which
// typically mean the application is not owned by a tenant the current
// credentials can manage
func subscriptionErrorHint(err error, tenantID string) error {
	if core.ErrHasStatus(err, http.StatusForbidden) {
		return fmt.Errorf("%w (access denied: the application is likely not owned by a tenant you can manage; run with the credentials of the application's owner tenant, e.g. from the parent tenant with a targets section selecting %s)", err, tenantID)
	}
	return err
}

// ensureApplication looks up the application and, when the spec has a source,
// creates it if missing and uploads its binary. The binary is uploaded on
// creation and, for existing applications, only with --replace (binary content
// cannot be compared, so unconditional uploads would break idempotency).
// Returns the application self link and whether to continue with subscription.
//
// Successful results are cached by name so that the create/upload work (and
// its result records) happen only once when applying to multiple tenants;
// targets which need the application at the same time wait for the first.
func (s *Syncer) ensureApplication(ctx context.Context, entry appEntry) (string, bool) {
	if entry.hosted != nil {
		return s.ensureHostedApplication(ctx, *entry.hosted)
	}
	return s.ensureAppSelfLink(entry.name, func() (string, bool) {
		return s.createApplication(ctx, entry)
	})
}

// createApplication is ensureApplication for an application which is not in
// the cache yet
func (s *Syncer) createApplication(ctx context.Context, entry appEntry) (string, bool) {
	// Prefer the application owned by the tenant running the sync: another
	// tenant may publish an application of the same name, which this tenant
	// can't subscribe to other tenants
	app := s.Client.Applications.Get(ctx, s.applicationRef(ctx, entry.name, entry.appType, s.baseTenant(ctx)))
	if app.Err == nil {
		s.setAppOwner(entry.name, app.Data.Get("owner.tenant.id").String())
	}

	if app.Err == nil && entry.source == nil {
		return s.cacheAppSelfLink(entry.name, app.Data.Self()), true
	}

	if app.Err != nil && entry.source == nil {
		s.record(entry.section, entry.name, ActionFailed, "lookup", app.Err)
		return "", false
	}

	// A source is given. List it without downloading to read the version:
	// the binary is uploaded when the application is new, has no binary yet
	// (e.g. an earlier upload failed), runs another version, or with --replace
	probe := *s.Resolver
	probe.SkipDownload = true
	listed, err := probe.Resolve(*entry.source)
	if err != nil {
		if entry.source.Optional && errors.Is(err, ErrNothingToDo) {
			s.record(entry.section, entry.name, ActionSkipped, err.Error(), nil)
		} else {
			s.record(entry.section, entry.name, ActionFailed, "resolve source", err)
		}
		return "", false
	}
	if len(listed) != 1 {
		s.record(entry.section, entry.name, ActionFailed, "",
			fmt.Errorf("application source must resolve to exactly one file, got %d (narrow it down with github.assets or github.tags)", len(listed)))
		return "", false
	}
	desiredVersion := archiveVersion(listed[0])

	exists := app.Err == nil
	currentVersion := ""
	reason := ""
	if exists {
		currentVersion = app.Data.Get("manifest.version").String()
		switch {
		case app.Data.Get("activeVersionId").String() == "" && currentVersion == "":
			reason = "no binary"
		case desiredVersion != "" && desiredVersion != currentVersion:
			reason = "version"
		case s.Replace:
			reason = "replace"
		}
		if reason == "" && entry.manifest == nil {
			detail := "version " + currentVersion + " already active"
			if desiredVersion == "" {
				detail = "binary upload skipped (no version in the source; use --replace to re-upload)"
			}
			return s.recordUnchangedBinary(ctx, entry, app.Data, detail)
		}
	}

	// With manifest overrides and nothing else to upload, the stored
	// manifest decides, which needs the shipped manifest from the download
	checkManifest := exists && reason == ""

	// A microservice can only be uploaded into a tenant which may host
	// microservices: fail before downloading and creating anything
	if !checkManifest && !s.checkMicroserviceHosting(ctx, entry) {
		return "", false
	}

	// Download before creating the application, so a failed download does
	// not leave an application without a binary behind
	files, ok := s.resolveSource(entry.section, entry.name, *entry.source)
	if !ok {
		return "", false
	}
	if len(files) != 1 {
		s.record(entry.section, entry.name, ActionFailed, "",
			fmt.Errorf("application source must resolve to exactly one file, got %d", len(files)))
		return "", false
	}
	if files[0].Path == "" {
		s.record(entry.section, entry.name, ActionFailed, "",
			fmt.Errorf("application source must provide a local file (url/linkOnly sources are not supported for application binaries)"))
		return "", false
	}

	uploadPath := files[0].Path
	overrides := ""
	var desired map[string]any
	if entry.manifest != nil {
		var err error
		desired, err = s.overriddenManifest(entry, files[0])
		if err != nil {
			return "", false
		}
		if checkManifest {
			stored := map[string]any{}
			if raw := app.Data.Get("manifest").Raw; raw != "" {
				_ = json.Unmarshal([]byte(raw), &stored)
			}
			drift := manifestDrift(stored, desired)
			if len(drift) == 0 {
				detail := "version " + currentVersion + " already active with the manifest overrides"
				if desiredVersion == "" {
					detail = "manifest overrides already active (no version in the source; use --replace to re-upload)"
				}
				return s.recordUnchangedBinary(ctx, entry, app.Data, detail)
			}
			reason = "manifest: " + strings.Join(drift, ", ")
			if !s.checkMicroserviceHosting(ctx, entry) {
				return "", false
			}
		}
		overrides = " with manifest overrides"
	}
	if patched, ok := contextPathManifest(entry, files[0], desired); ok {
		if desired == nil {
			overrides = " with context path " + entry.context
		}
		desired = patched
	}
	if desired != nil {
		dir, err := os.MkdirTemp("", "tenant-sync-manifest-*")
		if err != nil {
			s.record(entry.section, entry.name, ActionFailed, "apply manifest overrides", err)
			return "", false
		}
		defer os.RemoveAll(dir)
		uploadPath = filepath.Join(dir, files[0].Filename)
		if err := writePatchedZip(files[0].Path, uploadPath, desired); err != nil {
			s.record(entry.section, entry.name, ActionFailed, "apply manifest overrides", err)
			return "", false
		}
	}

	// The binary a rollback goes back to
	previousID := ""
	if exists {
		previousID = app.Data.Get("activeVersionId").String()
	}

	if !exists {
		appType := entry.appType
		if appType == "" {
			appType = "MICROSERVICE"
		}
		contextPath := entry.context
		if contextPath == "" {
			contextPath = entry.name
		}
		key := entry.key
		if key == "" {
			key = entry.name + "-application-key"
		}
		createResult := s.Client.Applications.Create(ctx, map[string]any{
			"name":        entry.name,
			"key":         key,
			"type":        appType,
			"contextPath": contextPath,
		})
		if createResult.Err != nil {
			s.record(entry.section, entry.name, ActionFailed, "create application", createResult.Err)
			return "", false
		}
		app = createResult
	}

	upload := s.Client.Applications.Upload(ctx, app.Data.ID(), applications.UploadFileOptions{
		FilePath:    uploadPath,
		Name:        files[0].Filename,
		ContentType: "application/zip",
	})
	if upload.Err != nil {
		detail := "upload binary " + files[0].Filename
		if !exists {
			detail = "created, but " + detail + " (retried on the next run)"
		}
		err := upload.Err
		if entry.section == SectionMicroservices && core.ErrHasStatus(err, http.StatusForbidden) {
			err = fmt.Errorf("%w (uploading microservices requires the tenant to be subscribed to %s, which its parent tenant or your Cumulocity provider controls, and ROLE_APPLICATION_MANAGEMENT_ADMIN)", err, FeatureMicroserviceHosting)
		}
		s.record(entry.section, entry.name, ActionFailed, detail, err)
		return "", false
	}

	action, detail := ActionUpdated, ""
	switch {
	case !exists:
		action, detail = ActionCreated, "created and uploaded "+files[0].Filename+overrides
	case reason == "no binary":
		detail = "uploaded " + files[0].Filename + overrides + " (the application had no binary)"
	case reason == "version":
		from := currentVersion
		if from == "" {
			from = "unknown"
		}
		detail = fmt.Sprintf("version %s -> %s (uploaded %s%s)", from, desiredVersion, files[0].Filename, overrides)
	case strings.HasPrefix(reason, "manifest: "):
		detail = fmt.Sprintf("%s differs (re-uploaded %s%s)", reason, files[0].Filename, overrides)
	default:
		detail = "re-uploaded " + files[0].Filename + overrides
	}

	// The uploaded binary is now the active one, which is never deleted
	uploadedID := upload.Data.Get("activeVersionId").String()
	deleted, err := s.deleteOldBinaries(ctx, entry, app.Data.ID(), uploadedID)
	detail += deleted
	if err != nil {
		s.record(entry.section, entry.name, ActionFailed, detail+"; delete old binaries", err)
	} else {
		s.record(entry.section, entry.name, action, detail, nil)
	}
	s.registerWait(entry, microserviceWait{
		appID:           app.Data.ID(),
		binaryID:        uploadedID,
		version:         cmp.Or(desiredVersion, files[0].Filename),
		previousID:      previousID,
		previousVersion: currentVersion,
	})
	return s.cacheAppSelfLink(entry.name, app.Data.Self()), true
}

// recordUnchangedBinary records an application whose binary needs no upload.
// The binaries beyond keepBinaries are still deleted, so lowering the number
// or binaries left over from earlier deployments are cleaned up on the next
// run.
func (s *Syncer) recordUnchangedBinary(ctx context.Context, entry appEntry, app jsonmodels.Application, detail string) (string, bool) {
	action := ActionUnchanged
	deleted, err := s.deleteOldBinaries(ctx, entry, app.ID(), app.Get("activeVersionId").String())
	if deleted != "" {
		action = ActionUpdated
		detail += deleted
	}
	if err != nil {
		s.record(entry.section, entry.name, ActionFailed, detail+"; delete old binaries", err)
	} else {
		s.record(entry.section, entry.name, action, detail, nil)
	}
	return s.cacheAppSelfLink(entry.name, app.Self()), true
}

// deleteOldBinaries deletes the oldest binaries of the application beyond the
// keepBinaries of the entry, never the active binary (read from the
// application when activeID is empty). It returns the note for the result
// detail, empty when nothing was deleted.
func (s *Syncer) deleteOldBinaries(ctx context.Context, entry appEntry, appID, activeID string) (string, error) {
	if entry.keepBinaries <= 0 {
		return "", nil
	}
	rotate := s.Client.Applications.RotateBinaries(ctx, appID, applications.RotateBinariesOptions{
		Keep:            entry.keepBinaries,
		ActiveVersionID: activeID,
	})
	note := ""
	if deleted, _ := rotate.Meta["deletedBinaries"].([]string); len(deleted) > 0 {
		note = fmt.Sprintf("; deleted %d old binaries", len(deleted))
	}
	return note, rotate.Err
}

// checkMicroserviceHosting records a failure and returns false when the
// entry is a microservice which the tenant running the sync can't host
// (unless --replace is given)
func (s *Syncer) checkMicroserviceHosting(ctx context.Context, entry appEntry) bool {
	if entry.section != SectionMicroservices || s.Replace {
		return true
	}
	if owner, hosting := s.microserviceHosting(ctx); !hosting {
		s.record(entry.section, entry.name, ActionFailed, "",
			fmt.Errorf("the tenant %s is not subscribed to %s, so it can't host microservices: ask its parent tenant (or your Cumulocity provider) to subscribe it, or use --replace to try the upload anyway", owner, FeatureMicroserviceHosting))
		return false
	}
	return true
}

// overriddenManifest returns the manifest shipped in the downloaded zip with
// the manifest overrides of the entry applied. A failure is recorded.
func (s *Syncer) overriddenManifest(entry appEntry, file ResolvedFile) (map[string]any, error) {
	shipped, err := readZipManifest(file.Path)
	if err != nil {
		s.record(entry.section, entry.name, ActionFailed, "read the shipped manifest", err)
		return nil, err
	}
	desired, err := applyManifestOverrides(shipped, entry.manifest)
	if err != nil {
		s.record(entry.section, entry.name, ActionFailed, "apply manifest overrides", err)
		return nil, err
	}
	return desired, nil
}

// contextPathManifest returns the manifest to upload with the contextPath of
// the entry, when the entry sets one and the manifest (desired, or else the
// one shipped in the zip) declares another: variants of one microservice
// would otherwise share the shipped context path. ok is false when nothing
// needs to change.
func contextPathManifest(entry appEntry, file ResolvedFile, desired map[string]any) (map[string]any, bool) {
	if entry.section != SectionMicroservices || entry.context == "" {
		return nil, false
	}
	manifest := desired
	if manifest == nil {
		// A zip without a readable manifest is uploaded as it is, and the
		// platform decides
		shipped, err := readZipManifest(file.Path)
		if err != nil {
			return nil, false
		}
		manifest = shipped
	}
	declared, _ := manifest["contextPath"].(string)
	if declared == "" || declared == entry.context {
		return nil, false
	}
	manifest["contextPath"] = entry.context
	return manifest, true
}

// FeatureMicroserviceHosting is the feature application which allows a tenant
// to host its own microservices. The parent tenant subscribes it.
const FeatureMicroserviceHosting = "feature-microservice-hosting"

// microserviceHosting reports whether the tenant running the sync (which
// owns the microservices it uploads) may host microservices. Only a
// subscription list which could be read and lacks the feature application
// counts as "no": when it can't be read, the upload is tried. The management
// tenant has no parent to subscribe it and hosts microservices without it.
func (s *Syncer) microserviceHosting(ctx context.Context) (string, bool) {
	owner := s.baseTenant(ctx)
	if owner == "" || owner == ManagementTenant {
		return owner, true
	}
	subs, known := s.tenantSubscriptions(ctx, owner, true)
	if !known {
		return owner, true
	}
	_, subscribed := subs.find(FeatureMicroserviceHosting, "")
	return owner, subscribed
}

// cacheAppSelfLink stores an application self link for reuse by later targets
func (s *Syncer) cacheAppSelfLink(name, selfLink string) string {
	s.locked(func(root *Syncer) {
		if root.appSelfLinks == nil {
			root.appSelfLinks = make(map[string]string)
		}
		root.appSelfLinks[name] = selfLink
	})
	return selfLink
}
