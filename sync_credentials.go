package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/authentication"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/microservices"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/model"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/op"
	"gopkg.in/yaml.v3"
)

// sectionServiceUserRoles are the roles each section needs inside a target
// tenant when the serviceUser credentials mode is used. Sections which run
// with the base credentials (features, applications, tenants) or which make
// no API calls in the target tenant (commands) need none. A test checks that
// every section is listed, so a new section has to declare its roles.
var sectionServiceUserRoles = map[string][]string{
	// Lookups used by several sections: tenant ID, application IDs
	// (valueFrom.application) and device IDs (valueFrom.device)
	"common": {"ROLE_TENANT_MANAGEMENT_READ", "ROLE_APPLICATION_MANAGEMENT_READ", "ROLE_INVENTORY_READ"},

	SectionTenants:                nil, // base credentials, before the targets
	SectionTenantOptions:          {"ROLE_OPTION_MANAGEMENT_READ", "ROLE_OPTION_MANAGEMENT_ADMIN"},
	SectionAlarmMapping:           {"ROLE_OPTION_MANAGEMENT_READ", "ROLE_OPTION_MANAGEMENT_ADMIN"},
	SectionFeatures:               nil, // base credentials
	SectionRetentionRules:         {"ROLE_RETENTION_RULE_READ", "ROLE_RETENTION_RULE_ADMIN"},
	SectionCertificateAuthority:   {"ROLE_TENANT_MANAGEMENT_READ", "ROLE_TENANT_MANAGEMENT_ADMIN"},
	SectionTrustedCertificates:    {"ROLE_TENANT_MANAGEMENT_READ", "ROLE_TENANT_MANAGEMENT_ADMIN"},
	SectionCertificateRevocations: {"ROLE_TENANT_MANAGEMENT_ADMIN"},
	SectionMicroservices:          nil, // base credentials
	SectionExtensions:             nil, // base credentials
	// Applications with owner: target are created, uploaded, subscribed
	// and get their extensions installed inside each target tenant
	SectionApplications: {"ROLE_APPLICATION_MANAGEMENT_READ", "ROLE_APPLICATION_MANAGEMENT_ADMIN", "ROLE_TENANT_MANAGEMENT_READ", "ROLE_TENANT_MANAGEMENT_ADMIN"},
	SectionDeviceGroups: {"ROLE_INVENTORY_READ", "ROLE_INVENTORY_ADMIN", "ROLE_INVENTORY_CREATE"},
	SectionSmartGroups:  {"ROLE_INVENTORY_READ", "ROLE_INVENTORY_ADMIN", "ROLE_INVENTORY_CREATE"},
	SectionGlobalRoles:  {"ROLE_USER_MANAGEMENT_READ", "ROLE_USER_MANAGEMENT_ADMIN"},
	// Dashboards refer to global roles by name
	SectionDashboards:     {"ROLE_INVENTORY_READ", "ROLE_INVENTORY_ADMIN", "ROLE_INVENTORY_CREATE", "ROLE_USER_MANAGEMENT_READ"},
	SectionInventoryRoles: {"ROLE_USER_MANAGEMENT_READ", "ROLE_USER_MANAGEMENT_ADMIN"},
	// Users are also assigned inventory roles on device groups
	SectionUsers: {"ROLE_USER_MANAGEMENT_READ", "ROLE_USER_MANAGEMENT_ADMIN", "ROLE_INVENTORY_READ"},
	// Rules list the users and change their global roles
	SectionGlobalRoleAssignments: {"ROLE_USER_MANAGEMENT_READ", "ROLE_USER_MANAGEMENT_ADMIN"},
	// The login options API accepts ROLE_TENANT_MANAGEMENT_ADMIN (as well as
	// ROLE_TENANT_ADMIN, which is deliberately not requested); SSO access
	// mappings reference global roles and applications by name
	SectionLoginOptions:  {"ROLE_TENANT_MANAGEMENT_READ", "ROLE_TENANT_MANAGEMENT_ADMIN", "ROLE_USER_MANAGEMENT_READ", "ROLE_APPLICATION_MANAGEMENT_READ"},
	SectionSoftware:      {"ROLE_INVENTORY_READ", "ROLE_INVENTORY_ADMIN", "ROLE_INVENTORY_CREATE"},
	SectionFirmware:      {"ROLE_INVENTORY_READ", "ROLE_INVENTORY_ADMIN", "ROLE_INVENTORY_CREATE"},
	SectionConfiguration: {"ROLE_INVENTORY_READ", "ROLE_INVENTORY_ADMIN", "ROLE_INVENTORY_CREATE"},
	// Collections are matched by their external identity (X-Id)
	SectionSmartRest:      {"ROLE_INVENTORY_READ", "ROLE_INVENTORY_ADMIN", "ROLE_INVENTORY_CREATE", "ROLE_IDENTITY_READ", "ROLE_IDENTITY_ADMIN"},
	SectionDigitalTwin:    {"ROLE_DIGITAL_TWIN_READ", "ROLE_DIGITAL_TWIN_DEFINITIONS_CREATE", "ROLE_DIGITAL_TWIN_DEFINITIONS_UPDATE", "ROLE_DIGITAL_TWIN_DEFINITIONS_ADMIN"},
	SectionSmartFunctions: {"ROLE_DATA_PREPARATION_RULES_READ", "ROLE_DATA_PREPARATION_RULES_ADMIN", "ROLE_DATA_PREPARATION_DEPLOYMENTS_READ", "ROLE_DATA_PREPARATION_DEPLOYMENTS_ADMIN"},
	SectionDeviceProfiles: {"ROLE_INVENTORY_READ", "ROLE_INVENTORY_ADMIN", "ROLE_INVENTORY_CREATE"},
	// The roles of the deployment-admin-api microservice (private preview)
	SectionDeploymentManager: {"ROLE_DEPLOYMENT_DEPLOYMENTS_READ", "ROLE_DEPLOYMENT_DEPLOYMENTS_ADMIN"},
	SectionCommands:          nil, // shell commands
}

// serviceUserRequiredRoles are the roles of all sections. A run requests
// only the roles of the sections its manifest uses (see
// serviceUserRolesFor), except when it keeps its subscriptions between runs
// or runs commands or hooks.
var serviceUserRequiredRoles = func() []string {
	seen := map[string]bool{}
	var roles []string
	for _, sectionRoles := range sectionServiceUserRoles {
		for _, role := range sectionRoles {
			if !seen[role] {
				seen[role] = true
				roles = append(roles, role)
			}
		}
	}
	sort.Strings(roles)
	return roles
}()

// releaseCredentials drops the credentials obtained for the targets once the
// run is done (nil when there is nothing to drop)
type releaseCredentials func(ctx context.Context) error

// credentialsReleaseTimeout bounds the cleanup after the run, which also
// runs when the run was interrupted
var credentialsReleaseTimeout = 2 * time.Minute

// resolveTargetCredentials obtains credentials for every target that is not
// the current tenant and stores them on the targets in place. roles are the
// roles the service users need (serviceUser mode). The returned release,
// when not nil, must be called after the run, also when an error is
// returned (credentials may have been provisioned before the error).
//
// With ContinueOnError, a target whose own credentials can't be obtained (no
// session, a rejected login, a subscription which fails) gets the error as
// its credentialsErr and the other targets are prepared. Errors which affect
// every target are still returned.
func (s *Syncer) resolveTargetCredentials(ctx context.Context, targets []Target, spec *TargetsSpec, roles []string) (releaseCredentials, error) {
	needed := false
	for _, target := range targets {
		if !target.Current && target.Auth == nil {
			needed = true
			break
		}
	}
	if !needed {
		return nil, nil
	}

	switch spec.CredentialsMode() {
	case CredentialsModeSessions:
		return nil, s.resolveSessionCredentials(targets, spec)
	case CredentialsModeTenantAdmin:
		return nil, s.resolveTenantAdminCredentials(ctx, targets)
	case CredentialsModeAuto:
		s.resolveKnownTenantAdminCredentials(ctx, targets)
		for _, target := range targets {
			if !target.Current && target.Auth == nil {
				return s.resolveServiceUserCredentials(ctx, targets, spec, roles)
			}
		}
		return nil, nil
	default:
		return s.resolveServiceUserCredentials(ctx, targets, spec, roles)
	}
}

// resolveServiceUserCredentials provisions a placeholder microservice (owned
// by the current tenant) with the given roles, subscribes it to every target
// tenant and uses the resulting per-tenant service users as credentials.
// This is the same pattern go-c8y-cli uses for "microservice service user"
// sessions.
//
// Without credentials.application the microservice is temporary: it gets a
// unique name (so concurrent runs don't clash) and the returned release
// deletes it, which removes its subscriptions and so its service users. A
// named microservice is kept, and release unsubscribes it from the targets
// (which removes the service users) unless keepSubscriptions is set.
func (s *Syncer) resolveServiceUserCredentials(ctx context.Context, targets []Target, spec *TargetsSpec, roles []string) (releaseCredentials, error) {
	creds := spec.Credentials
	if creds == nil {
		creds = &TargetCredentials{}
	}
	name := strings.TrimSpace(creds.Application)
	temporary := name == ""

	var appID, selfLink string
	var subscribed []string
	var release releaseCredentials
	if temporary {
		s.removeStaleTemporaryApplications(ctx, time.Now())
		var err error
		if name, err = newTemporaryApplicationName(time.Now()); err != nil {
			return nil, err
		}
		app := model.NewMicroservice(name)
		app.ContextPath = name
		app.RequiredRoles = roles
		created := s.Client.Microservices.Create(ctx, app)
		if created.Err != nil {
			return nil, fmt.Errorf("failed to create the temporary credentials application %q: %w", name, created.Err)
		}
		appID = created.Data.ID()
		selfLink = created.Data.Self()
		fmt.Printf("🔑 Created temporary credentials application %q (%s) with %d role(s)\n", name, appID, len(roles))
		slog.Info("Service user roles", "roles", strings.Join(roles, ","))
		release = func(ctx context.Context) error {
			// force unsubscribes every tenant first, which removes the
			// service users
			if deleted := s.Client.Microservices.Delete(ctx, appID, microservices.DeleteOptions{Force: true}); deleted.Err != nil {
				return fmt.Errorf("failed to delete the temporary credentials application %q (%s): %w; delete it to remove its service users from the target tenants", name, appID, deleted.Err)
			}
			fmt.Printf("🔑 Deleted temporary credentials application %q (service users removed)\n", name)
			return nil
		}
	} else {
		var err error
		if appID, selfLink, err = s.ensureCredentialsApplication(ctx, name, roles); err != nil {
			return nil, err
		}
		if !creds.KeepSubscriptions {
			release = func(ctx context.Context) error {
				var errs []string
				for _, tenantID := range subscribed {
					if result := s.Client.Microservices.Unsubscribe(ctx, tenantID, appID); result.Err != nil {
						errs = append(errs, fmt.Sprintf("%s: %s", tenantID, result.Err))
					}
				}
				if len(errs) > 0 {
					return fmt.Errorf("failed to unsubscribe credentials application %q, so its service users still exist in:\n  - %s", name, strings.Join(errs, "\n  - "))
				}
				fmt.Printf("🔑 Unsubscribed credentials application %q from %d tenant(s) (service users removed)\n", name, len(subscribed))
				return nil
			}
		}
	}

	// Subscribe the placeholder to every target tenant (409 = already
	// subscribed), as many tenants at a time as targets are applied
	var pending []*Target
	for i := range targets {
		if !targets[i].needsCredentials() {
			continue
		}
		pending = append(pending, &targets[i])
	}
	done := make([]bool, len(pending))
	subscribeErr := forEachTarget(ctx, len(pending), min(max(s.targetConcurrency, 1), len(pending)), func(i int) error {
		if s.ContinueOnError && ctx.Err() != nil {
			return ctx.Err()
		}
		result := s.Client.Microservices.Subscribe(ctx, pending[i].TenantID, selfLink)
		if result.Err != nil {
			err := fmt.Errorf("failed to subscribe credentials application %q to tenant %s: %w", name, pending[i].TenantID, result.Err)
			if s.ContinueOnError {
				pending[i].credentialsErr = err
				return nil
			}
			return err
		}
		done[i] = true
		return nil
	})
	// The tenants subscribed before an error are unsubscribed on release
	for i, target := range pending {
		if done[i] {
			subscribed = append(subscribed, target.TenantID)
		}
	}
	if s.ContinueOnError && ctx.Err() != nil {
		return release, ctx.Err()
	}
	if subscribeErr != nil {
		return release, subscribeErr
	}
	if !slices.ContainsFunc(targets, Target.needsCredentials) {
		// No target could be subscribed (ContinueOnError)
		return release, nil
	}

	// Fetch the per-tenant service users via the application bootstrap user
	bootstrap := s.Client.Microservices.BootstrapUser.Get(ctx, appID)
	if bootstrap.Err != nil {
		return release, fmt.Errorf("failed to get bootstrap user of credentials application %q: %w", name, bootstrap.Err)
	}

	bootstrapClient, err := api.NewClient(api.ClientOptions{
		BaseURL: s.Client.BaseURL().String(),
		Auth: authentication.AuthOptions{
			Tenant:   bootstrap.Data.Tenant(),
			Username: bootstrap.Data.Username(),
			Password: bootstrap.Data.Password(),
		},
	})
	if err != nil {
		return release, fmt.Errorf("failed to create a client for the bootstrap user of credentials application %q: %w", name, err)
	}
	if s.Requests != nil {
		s.Requests.ApplyTo(bootstrapClient)
	}

	users, err := s.serviceUsers(ctx, bootstrapClient, name, targets)
	if err != nil {
		return release, err
	}

	// Required roles are granted to a tenant's service user when the tenant
	// is subscribed, so tenants subscribed while the application had other
	// roles (by an older version of this tool, an earlier manifest or a run
	// which was killed before its cleanup) are subscribed again. A
	// temporary application is always new, so its subscriptions are too.
	if !temporary {
		if outdated := s.tenantsWithOtherServiceUserRoles(ctx, targets, users, roles); len(outdated) > 0 {
			for _, target := range outdated {
				tenantID := target.TenantID
				fmt.Printf("🔑 Re-subscribing credentials application %q to tenant %s to grant the required roles\n", name, tenantID)
				var err error
				if result := s.Client.Microservices.Unsubscribe(ctx, tenantID, appID); result.Err != nil {
					err = fmt.Errorf("failed to unsubscribe credentials application %q from tenant %s: %w", name, tenantID, result.Err)
				} else if result := s.Client.Microservices.Subscribe(ctx, tenantID, selfLink); result.Err != nil {
					err = fmt.Errorf("failed to subscribe credentials application %q to tenant %s: %w", name, tenantID, result.Err)
				}
				if err != nil {
					if !s.ContinueOnError || ctx.Err() != nil {
						return release, err
					}
					target.credentialsErr = err
				}
				delete(users, tenantID)
			}
			// The new subscriptions have new service users
			if users, err = s.serviceUsers(ctx, bootstrapClient, name, targets); err != nil {
				return release, err
			}
		}
	}

	for i := range targets {
		if !targets[i].needsCredentials() {
			continue
		}
		auth := users[targets[i].TenantID]
		targets[i].Auth = &auth
	}
	return release, nil
}

// ensureCredentialsApplication finds or creates the named placeholder
// microservice and sets its required roles
func (s *Syncer) ensureCredentialsApplication(ctx context.Context, name string, roles []string) (appID, selfLink string, err error) {
	existing, lookupErr := s.Client.Microservices.FindFirst(ctx, microservices.ListOptions{Name: name})
	found := lookupErr == nil
	if lookupErr != nil && !errors.Is(lookupErr, op.ErrNotFound) {
		return "", "", fmt.Errorf("failed to look up credentials application %q: %w", name, lookupErr)
	}

	rolesUpToDate := false
	if found {
		appID = existing.ID()
		selfLink = existing.Self()
		rolesUpToDate = stringSetEqual(existing.RequiredRoles(), roles)
	} else {
		app := model.NewMicroservice(name)
		app.ContextPath = name
		created := s.Client.Microservices.Create(ctx, app)
		if created.Err != nil {
			return "", "", fmt.Errorf("failed to create credentials application %q: %w", name, created.Err)
		}
		appID = created.Data.ID()
		selfLink = created.Data.Self()
		fmt.Printf("🔑 Created credentials application %q (%s)\n", name, appID)
	}

	if !rolesUpToDate {
		update := s.Client.Microservices.Update(ctx, appID, &model.Microservice{
			RequiredRoles: roles,
		})
		if update.Err != nil {
			return "", "", fmt.Errorf("failed to update required roles of credentials application %q: %w", name, update.Err)
		}
	}
	return appID, selfLink, nil
}

// goc8ycliSession is the subset of a go-c8y-cli session file used as
// credentials. Session files are JSON (YAML parses JSON, so YAML session
// files work too).
type goc8ycliSession struct {
	Path     string `yaml:"-"`
	Host     string `yaml:"host"`
	Tenant   string `yaml:"tenant"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// resolveSessionCredentials reads go-c8y-cli session files and matches them
// to the targets by tenant ID and then by domain (against the session host).
// With ContinueOnError, a target without a usable session gets the error as its
// credentialsErr instead.
func (s *Syncer) resolveSessionCredentials(targets []Target, spec *TargetsSpec) error {
	home := ""
	if spec.Credentials != nil {
		home = spec.Credentials.SessionHome
	}
	if home == "" {
		home = os.Getenv("C8Y_SESSION_HOME")
	}
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("failed to determine the session directory: %w", err)
		}
		home = filepath.Join(userHome, ".cumulocity")
	}

	sessions, err := loadSessionFiles(home)
	if err != nil {
		return err
	}

	var missing []string
	for i := range targets {
		if !targets[i].needsCredentials() {
			continue
		}
		session := matchSession(sessions, targets[i])
		if session == nil && s.ContinueOnError {
			targets[i].credentialsErr = fmt.Errorf("no go-c8y-cli session found in %s", home)
			continue
		}
		if session == nil {
			missing = append(missing, targets[i].Label())
			continue
		}
		if strings.HasPrefix(session.Password, "{encrypted}") {
			err := fmt.Errorf("session %s is encrypted: tenant-sync cannot decrypt go-c8y-cli sessions, store the password unencrypted or use the serviceUser credentials mode", session.Path)
			if s.ContinueOnError {
				targets[i].credentialsErr = err
				continue
			}
			return err
		}
		targets[i].Auth = &authentication.AuthOptions{
			Tenant:   session.Tenant,
			Username: session.Username,
			Password: session.Password,
		}
	}

	if len(missing) > 0 {
		return fmt.Errorf("no go-c8y-cli session found in %s for tenant(s): %s", home, strings.Join(missing, ", "))
	}
	return nil
}

// loadSessionFiles parses all readable session files in a directory
func loadSessionFiles(dir string) ([]goc8ycliSession, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to read the session directory %s: %w", dir, err)
	}

	var sessions []goc8ycliSession
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		switch strings.ToLower(filepath.Ext(entry.Name())) {
		case ".json", ".yaml", ".yml":
		default:
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		session := goc8ycliSession{Path: filepath.Join(dir, entry.Name())}
		if err := yaml.Unmarshal(raw, &session); err != nil {
			continue
		}
		if session.Username == "" || session.Password == "" {
			continue
		}
		sessions = append(sessions, session)
	}

	sort.Slice(sessions, func(i, j int) bool { return sessions[i].Path < sessions[j].Path })
	return sessions, nil
}

// matchSession finds the session for a target: first by tenant ID, then by
// the target domain appearing as the host of the session
func matchSession(sessions []goc8ycliSession, target Target) *goc8ycliSession {
	for i := range sessions {
		if sessions[i].Tenant != "" && sessions[i].Tenant == target.TenantID {
			return &sessions[i]
		}
	}
	if target.Domain == "" {
		return nil
	}
	for i := range sessions {
		if hostMatchesDomain(sessions[i].Host, target.Domain) {
			return &sessions[i]
		}
	}
	return nil
}

// hostMatchesDomain reports whether a session host (which may include a
// scheme, port or trailing slash) refers to the given tenant domain
func hostMatchesDomain(host, domain string) bool {
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")
	host = strings.TrimSuffix(strings.SplitN(host, "/", 2)[0], ".")
	host = strings.SplitN(host, ":", 2)[0]
	return host == strings.ToLower(strings.TrimSuffix(domain, "."))
}

// stringSetEqual compares two string slices ignoring order and duplicates
func stringSetEqual(a, b []string) bool {
	setA := make(map[string]bool, len(a))
	for _, v := range a {
		setA[v] = true
	}
	setB := make(map[string]bool, len(b))
	for _, v := range b {
		setB[v] = true
	}
	if len(setA) != len(setB) {
		return false
	}
	for v := range setA {
		if !setB[v] {
			return false
		}
	}
	return true
}

// missingServiceUsersError is returned when target tenants have no service
// user of the credentials application
type missingServiceUsersError struct {
	application string
	tenants     []string
}

func (e *missingServiceUsersError) Error() string {
	return fmt.Sprintf("no service user available for tenant(s) %s: check that the subscription of application %q succeeded",
		strings.Join(e.tenants, ", "), e.application)
}

// serviceUsers is fetchServiceUsers, except that with ContinueOnError a target
// without a service user gets the error as its credentialsErr
func (s *Syncer) serviceUsers(ctx context.Context, bootstrapClient *api.Client, name string, targets []Target) (map[string]authentication.AuthOptions, error) {
	users, err := fetchServiceUsers(ctx, bootstrapClient, name, targets)
	if !s.ContinueOnError || !errors.As(err, new(*missingServiceUsersError)) {
		return users, err
	}
	for i := range targets {
		if _, ok := users[targets[i].TenantID]; !ok && targets[i].needsCredentials() {
			targets[i].credentialsErr = &missingServiceUsersError{application: name, tenants: []string{targets[i].TenantID}}
		}
	}
	return users, nil
}

// fetchServiceUsers lists the service users of the placeholder application
// by tenant. Service users for freshly subscribed tenants can take a moment
// to appear, so it retries a few times until every target has one. When some
// still have none, it returns the users found with a
// missingServiceUsersError.
func fetchServiceUsers(ctx context.Context, bootstrapClient *api.Client, name string, targets []Target) (map[string]authentication.AuthOptions, error) {
	users := make(map[string]authentication.AuthOptions)
	var missing []string
	for attempt := range 5 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(serviceUserRetryDelay):
			}
		}

		result := bootstrapClient.Microservices.Current.ListUsers(ctx)
		if result.Err != nil {
			return nil, fmt.Errorf("failed to list service users of credentials application %q: %w", name, result.Err)
		}
		for user, err := range result.Items() {
			if err != nil {
				return nil, fmt.Errorf("failed to read service users of credentials application %q: %w", name, err)
			}
			users[user.Tenant()] = authentication.AuthOptions{
				Tenant:   user.Tenant(),
				Username: user.Username(),
				Password: user.Password(),
			}
		}

		missing = missing[:0]
		for _, target := range targets {
			if !target.needsCredentials() {
				continue
			}
			if _, ok := users[target.TenantID]; !ok {
				missing = append(missing, target.TenantID)
			}
		}
		if len(missing) == 0 {
			return users, nil
		}
	}
	return users, &missingServiceUsersError{application: name, tenants: missing}
}

// serviceUserRetryDelay is the wait between service user lookups (shorter
// in tests)
var serviceUserRetryDelay = 2 * time.Second

// tenantsWithOtherServiceUserRoles returns the target tenants whose service
// user lacks one of the required roles, or has a section role which this run
// doesn't need (so the credentials stay minimal). A tenant whose roles can't
// be read is not reported: the sections then report any missing permission.
func (s *Syncer) tenantsWithOtherServiceUserRoles(ctx context.Context, targets []Target, users map[string]authentication.AuthOptions, roles []string) []*Target {
	want := map[string]bool{}
	for _, role := range roles {
		want[role] = true
	}
	var outdated []*Target
	for i := range targets {
		target := &targets[i]
		auth, ok := users[target.TenantID]
		if !target.needsCredentials() || !ok {
			continue
		}
		user := s.Client.Users.Current.Get(api.WithAuth(ctx, auth))
		if user.Err != nil {
			slog.Debug("Could not read the roles of the service user", "tenant", target.TenantID, "err", user.Err)
			continue
		}
		have := map[string]bool{}
		for _, role := range user.Data.Get("effectiveRoles").Array() {
			have[role.Get("id").String()] = true
		}
		differs := false
		for role := range want {
			if !have[role] {
				differs = true
			}
		}
		for _, role := range serviceUserRequiredRoles {
			if have[role] && !want[role] {
				differs = true
			}
		}
		if differs {
			outdated = append(outdated, target)
		}
	}
	return outdated
}
