package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/microservices"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
)

// sectionDeclared reports, per section, whether the manifest has content for
// it. Only declared sections need roles in the target tenants. A test checks
// that every section is listed.
var sectionDeclared = map[string]func(m *Manifest) bool{
	SectionTenants:                func(m *Manifest) bool { return len(m.Tenants) > 0 },
	SectionTenantOptions:          func(m *Manifest) bool { return len(m.TenantOptions) > 0 },
	SectionAlarmMapping:           func(m *Manifest) bool { return !m.AlarmMapping.IsZero() },
	SectionFeatures:               func(m *Manifest) bool { return len(m.Features) > 0 },
	SectionRetentionRules:         func(m *Manifest) bool { return len(m.RetentionRules) > 0 },
	SectionCertificateAuthority:   func(m *Manifest) bool { return m.CertificateAuthority != nil },
	SectionTrustedCertificates:    func(m *Manifest) bool { return len(m.TrustedCertificates) > 0 },
	SectionCertificateRevocations: func(m *Manifest) bool { return len(m.CertificateRevocationLists) > 0 },
	SectionMicroservices:          func(m *Manifest) bool { return len(m.Microservices) > 0 },
	SectionExtensions:             func(m *Manifest) bool { return len(m.Extensions) > 0 },
	// Only applications with owner: target are managed inside the targets
	SectionApplications: func(m *Manifest) bool {
		return slices.ContainsFunc(m.Applications, ApplicationSpec.TargetOwned)
	},
	SectionDeviceGroups:          func(m *Manifest) bool { return len(m.DeviceGroups) > 0 },
	SectionSmartGroups:           func(m *Manifest) bool { return len(m.SmartGroups) > 0 },
	SectionDashboards:            func(m *Manifest) bool { return len(m.Dashboards) > 0 },
	SectionGlobalRoles:           func(m *Manifest) bool { return len(m.GlobalRoles) > 0 },
	SectionInventoryRoles:        func(m *Manifest) bool { return len(m.InventoryRoles) > 0 },
	SectionUsers:                 func(m *Manifest) bool { return len(m.Users) > 0 },
	SectionGlobalRoleAssignments: func(m *Manifest) bool { return len(m.GlobalRoleAssignments) > 0 },
	SectionLoginOptions:          func(m *Manifest) bool { return m.LoginOptions != nil },
	SectionSoftware:              func(m *Manifest) bool { return len(m.Software) > 0 },
	SectionFirmware:              func(m *Manifest) bool { return len(m.Firmware) > 0 },
	SectionConfiguration:         func(m *Manifest) bool { return len(m.Configuration) > 0 },
	SectionSmartRest:             func(m *Manifest) bool { return len(m.SmartRestTemplates) > 0 },
	SectionDigitalTwin:           func(m *Manifest) bool { return m.DigitalTwin != nil },
	SectionSmartFunctions:        func(m *Manifest) bool { return len(m.SmartFunctions) > 0 },
	SectionDeviceProfiles:        func(m *Manifest) bool { return len(m.DeviceProfiles) > 0 },
	SectionDeploymentManager:     func(m *Manifest) bool { return m.DeploymentManager.active() },
	SectionCommands:              func(m *Manifest) bool { return len(m.Commands) > 0 },
}

// manifestRunsShellCommands reports whether a target runs commands or hooks.
// They get the service user's credentials and may call any API, so they get
// the roles of all sections (plus credentials.roles).
func manifestRunsShellCommands(m *Manifest, only []string) bool {
	if len(m.Hooks.Pre) > 0 || len(m.Hooks.Post) > 0 {
		return true
	}
	if len(m.Commands) > 0 && sectionEnabled(only, SectionCommands) {
		return true
	}
	for section, hooks := range m.Hooks.Sections {
		if section == SectionTenants || !sectionEnabled(only, section) {
			continue
		}
		if len(hooks.Pre) > 0 || len(hooks.Post) > 0 {
			return true
		}
	}
	return false
}

// serviceUserRolesFor returns the roles requested for the service users of
// a run: the lookups every section uses, the roles of the sections which
// the manifest declares and --only selects, and credentials.roles. A run
// with commands or hooks, or which keeps its subscriptions between runs,
// gets the roles of all sections instead.
func serviceUserRolesFor(m *Manifest, only []string, creds *TargetCredentials) []string {
	seen := map[string]bool{}
	var roles []string
	add := func(list []string) {
		for _, role := range list {
			role = strings.TrimSpace(role)
			if role != "" && !seen[role] {
				seen[role] = true
				roles = append(roles, role)
			}
		}
	}

	add(sectionServiceUserRoles["common"])
	keep := creds != nil && creds.KeepSubscriptions
	if keep || m == nil || manifestRunsShellCommands(m, only) {
		add(serviceUserRequiredRoles)
	} else {
		for _, section := range SectionOrder {
			declared, ok := sectionDeclared[section]
			if !sectionEnabled(only, section) || (ok && !declared(m)) {
				continue
			}
			add(sectionServiceUserRoles[section])
		}
	}
	if creds != nil {
		add(creds.Roles)
	}
	sort.Strings(roles)
	return roles
}

// maxApplicationNameLength is the longest name a credentials application
// may have: microservice names must be kept under 23 characters
const maxApplicationNameLength = 22

// Temporary credentials applications are named
// tenant-sync-<creation time>-<random>, e.g. tenant-sync-0ghx2k-a9f. The
// creation time is the number of seconds since temporaryApplicationEpoch in
// base 36, zero padded to 6 characters (enough until 2094), so every name
// has exactly 22 characters (maxApplicationNameLength). The name is unique
// per run, and the creation time lets a later run remove applications which
// a killed run left behind.
const (
	temporaryApplicationPrefix = DefaultCredentialsApplication + "-"
	temporaryApplicationStamp  = 6
	temporaryApplicationRandom = 3
	temporaryApplicationLength = len(temporaryApplicationPrefix) + temporaryApplicationStamp + 1 + temporaryApplicationRandom
)

// staleTemporaryApplicationAge is how old a temporary application has to be
// before another run removes it (no run takes this long)
var staleTemporaryApplicationAge = 24 * time.Hour

// temporaryApplicationEpoch is the time the creation time in a temporary
// application name counts from
var temporaryApplicationEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// newTemporaryApplicationName returns a unique name for the temporary
// credentials application of a run
func newTemporaryApplicationName(now time.Time) (string, error) {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	suffix := make([]byte, temporaryApplicationRandom)
	for i := range suffix {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", fmt.Errorf("failed to generate the name of the temporary credentials application: %w", err)
		}
		suffix[i] = alphabet[n.Int64()]
	}
	seconds := max(int64(now.Sub(temporaryApplicationEpoch)/time.Second), 0)
	stamp := strconv.FormatInt(seconds, 36)
	if len(stamp) > temporaryApplicationStamp {
		return "", fmt.Errorf("the creation time %s does not fit in the name of the temporary credentials application", now.UTC().Format(time.RFC3339))
	}
	stamp = strings.Repeat("0", temporaryApplicationStamp-len(stamp)) + stamp
	return temporaryApplicationPrefix + stamp + "-" + string(suffix), nil
}

// temporaryApplicationCreated returns the creation time encoded in the name
// of a temporary credentials application, and false for any other name
func temporaryApplicationCreated(name string) (time.Time, bool) {
	if len(name) != temporaryApplicationLength {
		return time.Time{}, false
	}
	rest, ok := strings.CutPrefix(name, temporaryApplicationPrefix)
	if !ok {
		return time.Time{}, false
	}
	stamp, suffix, ok := strings.Cut(rest, "-")
	if !ok || len(stamp) != temporaryApplicationStamp || len(suffix) != temporaryApplicationRandom {
		return time.Time{}, false
	}
	for _, part := range []string{stamp, suffix} {
		for _, c := range part {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z') {
				return time.Time{}, false
			}
		}
	}
	seconds, err := strconv.ParseInt(stamp, 36, 64)
	if err != nil {
		return time.Time{}, false
	}
	return temporaryApplicationEpoch.Add(time.Duration(seconds) * time.Second), true
}

// removeStaleTemporaryApplications deletes the temporary credentials
// applications which runs that were killed before their cleanup left
// behind (older than staleTemporaryApplicationAge, so concurrent runs keep
// theirs). Deleting an application removes its subscriptions and so its
// service users. Failures are only logged.
func (s *Syncer) removeStaleTemporaryApplications(ctx context.Context, now time.Time) {
	result := s.Client.Microservices.ListAll(ctx, microservices.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
	})
	for app, err := range result.Items() {
		if err != nil {
			slog.Debug("Could not list the applications to remove stale temporary credentials applications", "err", err)
			return
		}
		created, ok := temporaryApplicationCreated(app.Name())
		if !ok || now.Sub(created) < staleTemporaryApplicationAge {
			continue
		}
		if deleted := s.Client.Microservices.Delete(ctx, app.ID(), microservices.DeleteOptions{Force: true}); deleted.Err != nil {
			slog.Debug("Could not remove a stale temporary credentials application", "name", app.Name(), "err", deleted.Err)
			continue
		}
		fmt.Printf("🔑 Removed stale temporary credentials application %q (created %s)\n", app.Name(), created.UTC().Format(time.RFC3339))
	}
}
