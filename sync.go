package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/op"
)

// Action describes the outcome of syncing a single item
type Action string

const (
	ActionCreated   Action = "created"
	ActionUpdated   Action = "updated"
	ActionUnchanged Action = "unchanged"
	ActionSkipped   Action = "skipped"  // nothing to do here, e.g. an optional source without files or a subscription only the owner tenant can change
	ActionExecuted  Action = "executed" // hook commands
	ActionPlanned   Action = "planned"  // dry-run
	ActionDeleted   Action = "deleted"  // only where the manifest opts in (state: absent, mode: exact)
	ActionFailed    Action = "failed"
)

// SyncToolFragment marks managed objects created by this tool so they can be
// queried, e.g. c8y inventory list --query "has(c8y_TenantSync)"
const SyncToolFragment = "c8y_TenantSync"

// Section names, used by --only filtering and in the apply order
const (
	SectionTenants                = "tenants"
	SectionTenantOptions          = "tenantOptions"
	SectionAlarmMapping           = "alarmMapping"
	SectionFeatures               = "features"
	SectionRetentionRules         = "retentionRules"
	SectionCertificateAuthority   = "certificateAuthority"
	SectionTrustedCertificates    = "trustedCertificates"
	SectionCertificateRevocations = "certificateRevocationLists"
	SectionMicroservices          = "microservices"
	SectionExtensions             = "extensions"
	SectionApplications           = "applications"
	SectionDeviceGroups           = "deviceGroups"
	SectionSmartGroups            = "smartGroups"
	SectionGlobalRoles            = "globalRoles"
	SectionInventoryRoles         = "inventoryRoles"
	SectionUsers                  = "users"
	SectionGlobalRoleAssignments  = "globalRoleAssignments"
	SectionLoginOptions           = "loginOptions"
	SectionDashboards             = "dashboards"
	SectionSoftware               = "software"
	SectionFirmware               = "firmware"
	SectionConfiguration          = "configuration"
	SectionSmartRest              = "smartrestTemplates"
	SectionDigitalTwin            = "digitalTwin"
	SectionSmartFunctions         = "smartFunctions"
	SectionDeviceProfiles         = "deviceProfiles"
	SectionDeploymentManager      = "deploymentManager"
	SectionCommands               = "commands"
)

// SectionOrder is the order sections are applied in. Global roles are synced
// before users so users can be given global roles created in the same run;
// inventory roles are synced after global roles and before users so the
// users' inventory roles can reference roles created in the same run;
// login options follow the users, so the global roles of SSO access mappings
// exist and the login changes come after the users who log in;
// repositories are synced before device profiles so profiles can reference
// the synced items; the Deployment Manager follows them, so the versions of
// its deployments can use the items and the deployment-admin-api
// microservice can be subscribed by the microservices section; custom commands run last so they can build on everything
// the manifest declares. Device groups are synced before global roles and
// users so roles and permissions can later be assigned on groups created in
// the same run. Smart groups follow the device groups; they are flat and
// can not be given inventory roles, so they are deleted in their own section
// (not after the users). Dashboards follow the applications, whose UI
// extensions can add widgets, and the global roles, which can limit who sees
// a dashboard. UI extensions are uploaded before the web applications so
// the applications can install extensions uploaded in the same run.
//
// Child tenants come first: the section runs once with the base credentials,
// before the targets are resolved (see Syncer.Apply), so tenants created in
// the run can be selected by the targets section and configured by all other
// sections in the same run.
var SectionOrder = []string{
	SectionTenants,
	SectionTenantOptions,
	SectionAlarmMapping,
	SectionFeatures,
	SectionRetentionRules,
	SectionCertificateAuthority,
	SectionTrustedCertificates,
	SectionCertificateRevocations,
	SectionMicroservices,
	SectionExtensions,
	SectionApplications,
	SectionDeviceGroups,
	SectionSmartGroups,
	SectionGlobalRoles,
	SectionInventoryRoles,
	SectionUsers,
	SectionGlobalRoleAssignments,
	SectionLoginOptions,
	SectionDashboards,
	SectionSoftware,
	SectionFirmware,
	SectionConfiguration,
	SectionSmartRest,
	SectionDigitalTwin,
	SectionSmartFunctions,
	SectionDeviceProfiles,
	SectionDeploymentManager,
	SectionCommands,
}

// ChangeResult records what happened to a single item
type ChangeResult struct {
	// Tenant is the label of the target tenant. It is only set when the run
	// covers tenants other than the current one.
	Tenant  string
	Section string
	Item    string
	Action  Action
	Detail  string
	Err     error
	// Attempts is the number of attempts the item took when it failed at
	// least once and --retry-failed applied it again (0 otherwise)
	Attempts int

	// target is the label of the target tenant the item belongs to (empty
	// for the tenants section), also in single-tenant runs
	target string
	// final marks a failure which is never retried (a failed hook, or a
	// microservice which didn't become ready)
	final bool
}

// DisplayItem returns the item prefixed with the tenant label (when set), as
// shown in the console output
func (r ChangeResult) DisplayItem() string {
	if r.Tenant != "" {
		return r.Tenant + ": " + r.Item
	}
	return r.Item
}

// Syncer applies a manifest to one or more tenants
type Syncer struct {
	Client      *api.Client
	Resolver    *SourceResolver
	DryRun      bool
	Replace     bool
	Concurrency int
	// Secrets holds the generated values (${generate:NAME}), if any
	Secrets *SecretStore

	// DryRunReader is a client for read-only lookups in dry-run mode (nil
	// without a session). The alarmMapping, smartGroups, dashboards, loginOptions,
	// inventoryRoles and users sections use it to compare the manifest with
	// the tenant; it never writes.
	DryRunReader *api.Client

	// Requests are the retries and the timeout of the clients the syncer
	// creates itself (nil: the defaults of the Cumulocity client)
	Requests *RequestSettings

	// Targets overrides the manifest targets section (set from CLI flags)
	Targets *TargetsSpec

	// Confirm asks the user to confirm the run once its targets are known,
	// before anything is changed (nil: no confirmation). The request holds
	// the targets and the child tenants of the run. It returns the parts to
	// leave out.
	Confirm func(ctx context.Context, req confirmRequest) (confirmation, error)
	// confirmation holds the parts of the run the user declined
	confirmation confirmation
	// declinedDomains are targets which don't exist, since the user declined
	// the tenants section which creates them
	declinedDomains []string
	// confirmedTargets are the targets resolved for the confirmation, used
	// by the first attempt instead of resolving them again (nil otherwise)
	confirmedTargets []Target

	// Verbose prints the lines of targets applied at the same time as they
	// happen, prefixed with the tenant, instead of grouping them by target
	// (set from --verbose and --debug)
	Verbose bool

	// GitHubActions wraps the output block of each finished target in a
	// GitHub Actions group, with an error annotation for a failed target,
	// when several targets are applied with plain output
	GitHubActions bool

	// HeartbeatInterval is the time between two heartbeat lines while
	// several targets are applied with plain output (0: 30s)
	HeartbeatInterval time.Duration

	// live shows the progress of the targets as bars on the terminal (nil:
	// plain output)
	live *liveView

	// targetConcurrency is the number of targets the run applies at the
	// same time (targets.workers or --workers; 0 or 1: one
	// after another)
	targetConcurrency int

	// WaitMode is the default wait.mode of the microservices uploaded in
	// the run (set from --wait; empty means none)
	WaitMode string

	// Results are the results of the run. The per-target views record
	// into the Results of the root Syncer.
	Results []ChangeResult

	// RetryFailed is how often the failed parts of a run are applied again
	// (--retry-failed), and RetryDelay the wait before the first retry,
	// doubled for each further one (0: no wait)
	RetryFailed int
	RetryDelay  time.Duration

	// ContinueOnError continues with the other targets after one stopped with an
	// error, and returns the errors of all of them (--on-error continue)
	ContinueOnError bool

	// retry selects what the current attempt applies again (nil: the first
	// attempt applies everything), and attempt records how far it got
	retry   *retryPlan
	attempt *attemptState
	// lastAttempt holds the results of the latest attempt only
	lastAttempt []ChangeResult

	// targetRun holds the fields which belong to the target being applied.
	// Each target is applied by its own view of the Syncer (see forTarget),
	// which has its own copy of them.
	targetRun

	// multiTarget is set when the run covers tenants other than the current
	// one, enabling per-tenant labels in the output
	multiTarget bool
	// microservicesApplied holds the labels of the targets whose
	// microservices section already ran before their credentials were
	// provisioned (see applyMicroservicesFirst)
	microservicesApplied map[string]bool
	// credentialsApplication is the credentials application named in the
	// targets section, which mode exact never unsubscribes
	credentialsApplication string

	// tenantSpecs are the child tenants of the manifest
	tenantSpecs []ChildTenantSpec

	// runCaches are the caches and the work done once per run, which all
	// targets share. Only the root Syncer's copy is used: the views reach
	// it through shared(), with the run lock held.
	runCaches

	// waitInterval is the time between two readiness checks of an uploaded
	// microservice (default: defaultWaitInterval)
	waitInterval time.Duration

	// run is the state the root Syncer and its per-target views share: the
	// lock which guards Results, the printed output and runCaches, and the
	// keyed-once operations in progress (created on first use)
	run *runState
}

// record records the result of an item and prints it to the output of the
// target. It is safe for concurrent use.
func (s *Syncer) record(section, item string, action Action, detail string, err error) {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	s.recordLocked(section, item, action, detail, err)
}

// recordLocked is record for a caller which holds the run lock
func (s *Syncer) recordLocked(section, item string, action Action, detail string, err error) {
	if err != nil {
		action = ActionFailed
	}
	var tenant, target string
	if s.activeTarget != nil {
		target = s.activeTarget.Label()
		if s.multiTarget {
			tenant = target
		}
	}
	result := ChangeResult{
		target:  target,
		Tenant:  tenant,
		Section: section,
		Item:    item,
		Action:  action,
		Detail:  detail,
		Err:     err,
	}
	root := s.state().root
	root.Results = append(root.Results, result)
	s.lastResult = len(root.Results) - 1
	printResult(s.output(), result)
}

// printResult prints a result line to w
func printResult(w io.Writer, result ChangeResult) {
	action, section, detail, err := result.Action, result.Section, result.Detail, result.Err
	symbol := map[Action]string{
		ActionCreated:   "✚",
		ActionUpdated:   "↻",
		ActionUnchanged: "✓",
		ActionSkipped:   "⏭",
		ActionExecuted:  "▸",
		ActionPlanned:   "→",
		ActionDeleted:   "−",
		ActionFailed:    "✗",
	}[action]

	line := fmt.Sprintf("  %s [%s] %s (%s)", symbol, section, result.DisplayItem(), action)
	if detail != "" {
		line += ": " + detail
	}
	if err != nil {
		line += ": " + err.Error()
	}
	fmt.Fprintln(w, line)
}

// syncMeta returns the bookkeeping fragment attached to created/updated
// items. It is passed as an upsert *annotation*, so it is written whenever
// something real changes but never participates in change detection — the
// syncedAt timestamp therefore records when the desired state last changed,
// without breaking idempotency.
func syncMeta() map[string]any {
	return map[string]any{
		"tool":     "tenant-sync",
		"syncedAt": time.Now().Format(time.RFC3339),
	}
}

// resolveSource resolves a source and reports how to proceed: ok means the
// files should be processed; otherwise the outcome (skipped for optional
// sources with nothing to do, failed for real errors) has been recorded.
func (s *Syncer) resolveSource(section, item string, source Source) (files []ResolvedFile, ok bool) {
	files, err := s.Resolver.Resolve(source)
	if err != nil {
		if source.Optional && errors.Is(err, ErrNothingToDo) {
			s.record(section, item, ActionSkipped, err.Error(), nil)
			return nil, false
		}
		s.record(section, item, ActionFailed, "resolve source", err)
		return nil, false
	}
	return files, true
}

// fetchFiles downloads the files which only reference a URL, for sections
// which read the file content. A failed download is recorded and the file
// left out; ok is false when any download failed.
func (s *Syncer) fetchFiles(section string, files []ResolvedFile) (fetched []ResolvedFile, ok bool) {
	ok = true
	fetched = make([]ResolvedFile, 0, len(files))
	for _, file := range files {
		if s.DryRun {
			fetched = append(fetched, file)
			continue
		}
		local, err := s.Resolver.Fetch(file)
		if err != nil {
			s.record(section, file.Filename, ActionFailed, "", err)
			ok = false
			continue
		}
		fetched = append(fetched, local)
	}
	return fetched, ok
}

// notDownloaded reports whether a resolved file is a remote asset which
// dry-run mode lists without downloading (so its content cannot be read)
func (s *Syncer) notDownloaded(file ResolvedFile) bool {
	if !s.DryRun {
		return false
	}
	if file.Path == "" {
		return true
	}
	_, err := os.Stat(file.Path)
	return err != nil
}

// jsonEqual compares a desired Go value with an existing JSON fragment by
// normalising both through JSON. Used to decide whether an update is needed.
func jsonEqual(desired any, existingRaw string) bool {
	desiredJSON, err := json.Marshal(desired)
	if err != nil {
		return false
	}
	var a, b any
	if err := json.Unmarshal(desiredJSON, &a); err != nil {
		return false
	}
	if err := json.Unmarshal([]byte(existingRaw), &b); err != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// actionFromResult maps an op.Result status + meta to a sync action
func actionFromResult(status op.Status, meta map[string]any) Action {
	switch status {
	case op.StatusCreated:
		return ActionCreated
	case op.StatusUpdated:
		return ActionUpdated
	case op.StatusSkipped:
		return ActionUnchanged
	}
	if meta != nil {
		if found, ok := meta["found"].(bool); ok && !found {
			return ActionCreated
		}
	}
	return ActionUnchanged
}

// Apply provisions the child tenants, then resolves the target tenants and
// applies the manifest to each of them in turn. The tenants section runs once
// with the base credentials, before the targets are resolved, so a tenant
// created in this run can be a target of the same run. The applications and
// features sections always run with the base credentials (their APIs address
// other tenants by ID from the parent); all other sections run with the
// target tenant's own credentials.
//
// Credentials provisioned for the targets (the serviceUser mode) are dropped
// once the targets are done, also when the run fails or is interrupted.
func (s *Syncer) Apply(ctx context.Context, manifest *Manifest, only []string) (err error) {
	// The tenantAdmin credentials mode logs in with the admin credentials of
	// the tenants section, also when the section itself is not applied
	s.tenantSpecs = manifest.Tenants
	s.activeTarget = nil
	if spec := cmp.Or(s.Targets, manifest.Targets); spec != nil && spec.Credentials != nil {
		s.credentialsApplication = strings.TrimSpace(spec.Credentials.Application)
	}
	if s.retry.appliesTenants(only) {
		started := time.Now()
		err := s.applyChildTenants(ctx, manifest)
		s.recordSectionTime("", SectionTenants, time.Since(started))
		s.attempt.tenantsDone(err)
		if err != nil {
			return err
		}
		if s.retry.onlyTenants(only) {
			// Nothing else to apply: the targets are not resolved (which
			// could provision credentials in the target tenants)
			return nil
		}
	}

	spec := s.Targets
	if spec == nil {
		spec = manifest.Targets
	}
	s.targetConcurrency = spec.WorkerCount()

	var targets []Target
	if s.DryRun {
		// No API calls in dry-run mode: describe the selection instead of
		// resolving it
		targets = dryRunTargets(spec)
	} else if s.confirmedTargets != nil {
		targets, s.confirmedTargets = s.confirmedTargets, nil
	} else {
		targets, err = s.resolveTargets(ctx, spec, s.declinedDomains...)
		if err != nil {
			return err
		}
	}

	targets = s.confirmation.selectTargets(targets)

	// Labels name the tenants whenever the full run covers other tenants,
	// also on a retry of only some of them
	s.multiTarget = len(targets) > 1 || (len(targets) == 1 && !targets[0].Current)
	targets = s.retry.selectTargets(targets)
	s.attempt.targetsResolved(targets)
	if len(targets) == 0 && len(s.confirmation.skipTargets) > 0 {
		// Only the tenants section was confirmed
		return nil
	}

	// Every source of the sections to apply is resolved once, up front:
	// the targets then find them in the cache, and a source which can't
	// be resolved shows up before any target is changed
	if len(targets) > 0 {
		s.prefetchSources(ctx, manifest, s.retry.sections(only))
	}

	s.microservicesApplied = nil
	if !s.DryRun && len(targets) > 0 {
		if err := s.applyMicroservicesFirst(ctx, manifest, targets, only); err != nil {
			s.WaitForMicroservices(ctx)
			return err
		}
		var creds *TargetCredentials
		if spec != nil {
			creds = spec.Credentials
		}
		pending := 0
		for _, target := range targets {
			if !target.Current && target.Auth == nil {
				pending++
			}
		}
		done := func(string) {}
		if pending > 0 {
			done = s.live.step(fmt.Sprintf("Preparing credentials for %d %s", pending, plural(pending, "tenant", "tenants")))
		}
		release, credErr := s.resolveTargetCredentials(ctx, targets, spec, serviceUserRolesFor(manifest, s.retry.sections(only), creds))
		for _, target := range targets {
			if target.credentialsErr != nil {
				pending--
			}
		}
		if credErr == nil && pending > 0 {
			done(fmt.Sprintf("Prepared credentials for %d %s", pending, plural(pending, "tenant", "tenants")))
		} else {
			done("")
		}
		if release != nil {
			defer func() {
				// The run may have been interrupted (ctx cancelled): the
				// cleanup still gets its own time to finish
				releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), credentialsReleaseTimeout)
				defer cancel()
				for i := range targets {
					targets[i].Auth = nil
				}
				done := s.live.step("Removing the temporary credentials")
				releaseErr := release(releaseCtx)
				done("")
				if releaseErr != nil {
					fmt.Fprintf(os.Stderr, "⚠️  %s\n", releaseErr)
					err = errors.Join(err, releaseErr)
				}
			}()
		}
		if credErr != nil {
			return credErr
		}
	}

	if err := s.applyTargets(ctx, manifest, targets, only); err != nil {
		// The microservices uploaded so far are still waited for, so the
		// report tells whether they started
		s.WaitForMicroservices(ctx)
		return err
	}
	s.WaitForMicroservices(ctx)
	return nil
}

// applyTargets applies the manifest to the targets with a pool of
// targetConcurrency workers (one after another by default). A failed target
// stops only itself, but no further targets are started after it; the
// targets already running finish (see forEachTarget). With ContinueOnError, only a
// cancelled ctx stops further targets from starting, and the errors of all
// failed targets are returned as targetErrors.
func (s *Syncer) applyTargets(ctx context.Context, manifest *Manifest, targets []Target, only []string) error {
	limit := min(max(s.targetConcurrency, 1), len(targets))
	phase := s.startPhase(ctx, targetsPhaseTitle, len(targets), limit, true)
	defer phase.end()
	if !s.ContinueOnError {
		return forEachTarget(ctx, len(targets), limit, func(i int) error {
			return s.runTarget(ctx, manifest, &targets[i], only, phase)
		})
	}

	s.state().failures.add(targets)
	stopped := forEachTarget(ctx, len(targets), limit, func(i int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The label of the current tenant can change while it is applied
		label := targets[i].Label()
		s.state().failures.set(label, s.runTarget(ctx, manifest, &targets[i], only, phase))
		return nil
	})
	if stopped != nil {
		stopped = ctx.Err()
	}
	return errors.Join(s.state().failures.err(), stopped)
}

// runTarget applies the manifest to one target through its own view of the
// Syncer, which shares the run state (results, caches) with the other
// targets. When other targets of the phase are applied at the same time,
// the output of the target is grouped (or prefixed, see withTargetOutput)
// and its error names the tenant, as it does with ContinueOnError.
func (s *Syncer) runTarget(ctx context.Context, manifest *Manifest, target *Target, only []string, phase *targetPhase) error {
	view := s.forTarget(target)
	concurrent := phase.concurrent()
	if concurrent {
		// Log lines (on stderr) are not grouped with the output of the
		// target, so they name its tenant
		ctx = withTargetLabel(ctx, target.Label())
	}
	targetCtx := ctx
	if target.Auth != nil {
		targetCtx = api.WithAuth(ctx, *target.Auth)
	}
	return s.withTargetOutput(view, phase, func() error {
		if s.multiTarget {
			fmt.Fprintf(view.output(), "\n🏢 Tenant: %s\n", target.Description())
		}
		err := target.credentialsErr
		if err == nil {
			err = view.applyTarget(targetCtx, ctx, manifest, s.retry.targetSections(target.Label(), only))
		}
		continued := s.ContinueOnError && s.multiTarget
		if err != nil && continued {
			fmt.Fprintf(view.output(), "  ✗ Tenant stopped: %s\n", err)
		}
		if err != nil && (concurrent || continued) {
			err = fmt.Errorf("%s: %w", target.Label(), err)
		}
		return err
	})
}

// applyTarget runs the pre hooks, all requested sections of the manifest in
// order, and finally the post hooks for a single target tenant. Hooks always
// run when defined, regardless of any --only section filter; a failing pre
// hook aborts the run.
//
// ctx carries the target tenant's credentials; baseCtx the base credentials
// of the current tenant (used by the sections that address the target tenant
// by ID from the parent).
func (s *Syncer) applyTarget(ctx, baseCtx context.Context, manifest *Manifest, only []string) error {
	label := ""
	if s.activeTarget != nil {
		label = s.activeTarget.Label()
	}
	started := time.Now()
	defer func() { s.recordTargetTime(label, time.Since(started)) }()

	s.dryRunPending = nil
	s.roleDeletes = nil
	s.globalRoleDeletes = nil
	s.deviceGroupDeletes = nil
	deleteAfter := deferredDeleteSection(only)
	if err := s.runHooks(ctx, "pre", manifest.Hooks.Pre); err != nil {
		return err
	}
	// Post hooks run even when a section fails, so cleanup-style hooks
	// always get a chance to execute
	defer s.runHooks(ctx, "post", manifest.Hooks.Post)
	sections := s.targetSectionOrder(only)
	for i, section := range sections {
		s.progress.sectionStarted(section, i+1, len(sections))

		// Section hooks run around the section (and only when the section
		// itself runs). Like the global hooks, a failing pre hook aborts and
		// post hooks always run.
		sectionHooks := manifest.Hooks.Sections[section]
		if err := s.runHooks(ctx, "sections."+section+".pre", sectionHooks.Pre); err != nil {
			return err
		}

		sectionStarted := time.Now()
		var err error
		switch section {
		case SectionTenantOptions:
			err = s.SyncTenantOptions(ctx, manifest.TenantOptions)
		case SectionAlarmMapping:
			err = s.SyncAlarmMapping(ctx, manifest.AlarmMapping)
		case SectionFeatures:
			err = s.SyncFeatures(baseCtx, manifest.Features)
		case SectionRetentionRules:
			err = s.SyncRetentionRules(ctx, manifest.RetentionRules)
		case SectionCertificateAuthority:
			err = s.SyncCertificateAuthority(ctx, manifest.CertificateAuthority)
		case SectionTrustedCertificates:
			err = s.SyncTrustedCertificates(ctx, manifest.TrustedCertificates)
		case SectionCertificateRevocations:
			err = s.SyncCertificateRevocationLists(ctx, manifest.CertificateRevocationLists)
		case SectionMicroservices:
			err = s.SyncMicroservices(baseCtx, manifest.Microservices)
		case SectionExtensions:
			err = s.SyncExtensions(baseCtx, manifest.Extensions)
		case SectionApplications:
			err = s.SyncApplicationsIn(ctx, baseCtx, manifest.Applications)
		case SectionDeviceGroups:
			err = s.SyncDeviceGroups(ctx, manifest.DeviceGroups)
		case SectionSmartGroups:
			err = s.SyncSmartGroups(ctx, manifest.SmartGroups)
		case SectionGlobalRoles:
			err = s.SyncGlobalRoles(ctx, manifest.GlobalRoles)
		case SectionInventoryRoles:
			err = s.SyncInventoryRoles(ctx, manifest.InventoryRoles)
		case SectionUsers:
			err = s.SyncUsers(ctx, manifest.Users)
		case SectionGlobalRoleAssignments:
			err = s.SyncGlobalRoleAssignments(ctx, manifest.GlobalRoleAssignments, manifest.GlobalRoles, manifest.Users)
		case SectionLoginOptions:
			err = s.SyncLoginOptions(ctx, manifest.LoginOptions)
		case SectionDashboards:
			err = s.SyncDashboards(ctx, manifest.Dashboards, manifest.GlobalRoles)
		case SectionSoftware:
			err = s.SyncSoftware(ctx, manifest.Software)
		case SectionFirmware:
			err = s.SyncFirmware(ctx, manifest.Firmware)
		case SectionConfiguration:
			err = s.SyncConfiguration(ctx, manifest.Configuration)
		case SectionSmartRest:
			err = s.SyncSmartRestTemplates(ctx, manifest.SmartRestTemplates)
		case SectionDigitalTwin:
			err = s.SyncDigitalTwin(ctx, manifest.DigitalTwin)
		case SectionSmartFunctions:
			err = s.SyncSmartFunctions(ctx, manifest.SmartFunctions)
		case SectionDeviceProfiles:
			err = s.SyncDeviceProfiles(ctx, manifest.DeviceProfiles)
		case SectionDeploymentManager:
			err = s.SyncDeploymentManager(ctx, manifest.DeploymentManager)
		case SectionCommands:
			err = s.SyncCommands(ctx, manifest.Commands)
		}

		// Inventory roles, global roles and device groups with state
		// absent are deleted once the users section has run (or after the
		// last of these sections which --only selects), since Cumulocity
		// refuses to delete an inventory role which is still assigned and
		// the users may still use the roles and groups until then
		if err == nil && section == deleteAfter {
			s.runDeferredDeletes(ctx)
		}

		s.runHooks(ctx, "sections."+section+".post", sectionHooks.Post)
		s.recordSectionTime(label, section, time.Since(sectionStarted))
		s.attempt.sectionDone(s.activeTarget, section, err)

		if err != nil {
			return fmt.Errorf("%s: %w", section, err)
		}
	}
	return nil
}

// targetSectionOrder returns the sections applyTarget runs for the active
// target, in order
func (s *Syncer) targetSectionOrder(only []string) []string {
	var sections []string
	for _, section := range SectionOrder {
		if section == SectionTenants || !sectionEnabled(only, section) {
			// The tenants section runs once before the targets (see Apply)
			continue
		}
		if section == SectionMicroservices && s.activeTarget != nil && s.microservicesApplied[s.activeTarget.Label()] {
			// It ran before the target's credentials were provisioned
			continue
		}
		sections = append(sections, section)
	}
	return sections
}

// applyMicroservicesFirst runs the microservices section for every target
// which needs its own credentials, before the credentials are provisioned.
// The section only uses the base credentials. Some roles the service users
// need are defined by microservices (e.g. ROLE_DEPLOYMENT_* by
// deployment-admin-api), and Cumulocity refuses to subscribe the
// credentials application to a tenant which does not have all its required
// roles, so the microservices which define them have to be subscribed
// first. The targets are marked so applyTarget does not run the section
// again.
func (s *Syncer) applyMicroservicesFirst(ctx context.Context, manifest *Manifest, targets []Target, only []string) error {
	if len(manifest.Microservices) == 0 {
		return nil
	}
	// The targets which need the section run first
	var pending []*Target
	for i := range targets {
		target := &targets[i]
		if target.Current || target.Auth != nil {
			continue
		}
		if !sectionEnabled(s.retry.targetSections(target.Label(), only), SectionMicroservices) {
			continue
		}
		pending = append(pending, target)
	}
	if len(pending) == 0 {
		return nil
	}
	fmt.Fprintf(s.output(), "\n🧩 Subscribing microservices before creating the service users (they may define roles the service users need)\n")

	// The microservices are uploaded once (see ensureAppSelfLink); the
	// subscriptions of the targets run with the target concurrency
	var mu sync.Mutex
	applied := map[string]bool{}
	limit := min(max(s.targetConcurrency, 1), len(pending))
	phase := s.startPhase(ctx, microservicesPhaseTitle, len(pending), limit, true)
	defer phase.end()
	err := forEachTarget(ctx, len(pending), limit, func(i int) error {
		target := pending[i]
		view := s.forTarget(target)
		err := s.withTargetOutput(view, phase, func() error {
			if s.multiTarget {
				fmt.Fprintf(view.output(), "\n🏢 Tenant: %s\n", target.Description())
			}
			view.progress.sectionStarted(SectionMicroservices, 1, 1)
			started := time.Now()
			sectionHooks := manifest.Hooks.Sections[SectionMicroservices]
			if err := view.runHooks(ctx, "sections."+SectionMicroservices+".pre", sectionHooks.Pre); err != nil {
				return err
			}
			err := view.SyncMicroservices(ctx, manifest.Microservices)
			view.runHooks(ctx, "sections."+SectionMicroservices+".post", sectionHooks.Post)
			elapsed := time.Since(started)
			s.recordSectionTime(target.Label(), SectionMicroservices, elapsed)
			s.recordTargetTime(target.Label(), elapsed)
			s.attempt.sectionDone(target, SectionMicroservices, err)
			if err != nil {
				return fmt.Errorf("%s: %w", SectionMicroservices, err)
			}
			mu.Lock()
			applied[target.Label()] = true
			mu.Unlock()
			return nil
		})
		if err != nil && limit > 1 {
			err = fmt.Errorf("%s: %w", target.Label(), err)
		}
		return err
	})
	phase.end()
	if len(applied) > 0 {
		if s.microservicesApplied == nil {
			s.microservicesApplied = map[string]bool{}
		}
		for label := range applied {
			s.microservicesApplied[label] = true
		}
	}
	return err
}

// applyChildTenants runs the tenants section with its section hooks. It runs
// once per run with the base credentials (not per target).
func (s *Syncer) applyChildTenants(ctx context.Context, manifest *Manifest) error {
	sectionHooks := manifest.Hooks.Sections[SectionTenants]
	if err := s.runHooks(ctx, "sections."+SectionTenants+".pre", sectionHooks.Pre); err != nil {
		return err
	}
	err := s.SyncTenants(ctx, manifest.Tenants)
	s.runHooks(ctx, "sections."+SectionTenants+".post", sectionHooks.Post)
	if err != nil {
		return fmt.Errorf("%s: %w", SectionTenants, err)
	}
	return nil
}

// sectionEnabled reports whether a section is selected by the --only filter
// (an empty filter selects all sections)
func sectionEnabled(only []string, section string) bool {
	if len(only) == 0 {
		return true
	}
	for _, name := range only {
		if strings.EqualFold(strings.TrimSpace(name), section) {
			return true
		}
	}
	return false
}

// onlySections reports whether the --only filter selects nothing but the
// given section
func onlySections(only []string, section string) bool {
	if len(only) == 0 {
		return false
	}
	for _, name := range only {
		if !strings.EqualFold(strings.TrimSpace(name), section) {
			return false
		}
	}
	return true
}

// Summary aggregates results per action
func (s *Syncer) Summary() (counts map[Action]int, failures []ChangeResult) {
	counts = make(map[Action]int)
	for _, result := range s.Results {
		counts[result.Action]++
		if result.Action == ActionFailed {
			failures = append(failures, result)
		}
	}
	return counts, failures
}

// PrintSummary prints the aggregated results
func (s *Syncer) PrintSummary(elapsed time.Duration) {
	counts, failures := s.Summary()

	fmt.Println("\n" + strings.Repeat("─", 50))

	keys := make([]string, 0, len(counts))
	for action := range counts {
		keys = append(keys, string(action))
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	total := 0
	for _, key := range keys {
		count := counts[Action(key)]
		total += count
		parts = append(parts, fmt.Sprintf("%d %s", count, key))
	}
	fmt.Printf("Total: %d item(s) (%s)\n", total, strings.Join(parts, ", "))
	fmt.Printf("⏱️  Total time: %.1fs\n", elapsed.Seconds())

	if len(failures) > 0 {
		fmt.Printf("\n❌ Failures:\n")
		for _, failure := range failures {
			fmt.Printf("  • [%s] %s: %v\n", failure.Section, failure.DisplayItem(), failure.Err)
		}
	}
}
