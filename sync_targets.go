package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/authentication"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/currenttenant"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
)

// Target is a single tenant the manifest is applied to
type Target struct {
	// TenantID of the target. Empty for the implicit current-tenant target
	// when no targets are configured (resolved lazily where needed).
	TenantID string

	// Domain of the tenant (informational; used for session matching)
	Domain string

	// Company name of the tenant (informational; shown in the console output)
	Company string

	// Current marks the current tenant (the one the base credentials belong to)
	Current bool

	// Selected marks the current tenant when the targets select it, and not
	// only because no targets are given
	Selected bool

	// Auth carries the tenant-specific credentials. Nil means the base
	// client credentials are used (only valid for the current tenant).
	Auth *authentication.AuthOptions

	// credentialsErr is why the target has no credentials, when the run
	// continues with the other targets (--on-error continue). The target is not
	// applied and fails with this error.
	credentialsErr error
}

// needsCredentials reports whether credentials still have to be obtained
// for the target
func (t Target) needsCredentials() bool {
	return !t.Current && t.Auth == nil && t.credentialsErr == nil
}

// Label returns the display name used to prefix result items
func (t Target) Label() string {
	if t.TenantID != "" {
		return t.TenantID
	}
	return "current"
}

// ShortDescription names the target in the progress lines: its ID with
// its domain (or its company without a domain), e.g. "t12345
// (acme.example.com)", or the ID alone
func (t Target) ShortDescription() string {
	if detail := t.shortDetail(); detail != "" {
		return t.Label() + " (" + detail + ")"
	}
	return t.Label()
}

// shortDetail is the domain of the target, else its company ("" when
// neither is known)
func (t Target) shortDetail() string {
	if domain := strings.TrimSpace(t.Domain); domain != "" {
		return domain
	}
	return strings.TrimSpace(t.Company)
}

// Description returns a human friendly description of the target, adding the
// tenant's domain and company (when known) to its ID, e.g.
// "t12345 (acme.example.com, Acme Corp, current tenant)"
func (t Target) Description() string {
	var details []string
	if t.Domain != "" {
		details = append(details, t.Domain)
	}
	if t.Company != "" && !strings.EqualFold(t.Company, t.Domain) {
		details = append(details, t.Company)
	}
	if t.Current && t.TenantID != "" && t.TenantID != "current tenant" {
		details = append(details, "current tenant")
	}
	if len(details) == 0 {
		return t.Label()
	}
	return fmt.Sprintf("%s (%s)", t.Label(), strings.Join(details, ", "))
}

// targetFromTenant builds a target from a tenant listing entry
func targetFromTenant(item jsonmodels.Tenant) Target {
	return Target{TenantID: item.ID(), Domain: item.Domain(), Company: item.Get("company").String()}
}

// resolveTargets expands the targets spec into the list of tenants the
// manifest is applied to. The current tenant (when included) is always first.
//
// expected are the domains of tenants which may not exist yet (the tenants
// section creates them): a missing one is left out instead of failing, and a
// selection without any match returns no targets.
func (s *Syncer) resolveTargets(ctx context.Context, spec *TargetsSpec, expected ...string) ([]Target, error) {
	if !spec.HasRemoteSelection() {
		// Current tenant only: the base credentials apply and no tenant
		// lookups are needed (preserves the single-tenant behaviour)
		return []Target{{Current: true, Selected: spec.selectsCurrent()}}, nil
	}

	current := s.Client.Tenants.Current.Get(ctx, currenttenant.GetOptions{})
	if current.Err != nil {
		return nil, fmt.Errorf("failed to get current tenant: %w", current.Err)
	}
	currentID := current.Data.Name()

	var targets []Target
	seen := map[string]bool{}
	add := func(t Target) {
		if t.TenantID == "" || seen[t.TenantID] {
			return
		}
		seen[t.TenantID] = true
		t.Current = t.TenantID == currentID
		t.Selected = t.Current
		targets = append(targets, t)
	}

	if spec.IncludesCurrent() {
		add(Target{TenantID: currentID, Domain: current.Data.DomainName()})
	}

	if spec.AllChildren {
		children, err := s.listChildTenants(ctx, currentID)
		if err != nil {
			return nil, err
		}
		for _, item := range children {
			add(targetFromTenant(item))
		}
		if len(children) == 0 && len(expected) == 0 {
			fmt.Printf("⚠️  targets.allChildren matched no child tenants of %s\n", currentID)
		}
	}

	for _, entry := range spec.Tenants {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !isDomainReference(entry) {
			target := Target{TenantID: entry}
			if entry == currentID {
				target.Domain = current.Data.DomainName()
			} else if tenant := s.Client.Tenants.Get(ctx, entry); tenant.Err == nil {
				// Only used for display: the lookup is best effort, the
				// target still works without it
				target = targetFromTenant(tenant.Data)
				target.TenantID = entry
			}
			add(target)
			continue
		}
		// The tenant running the sync can't list itself (only its child
		// tenants), so the same manifest also runs from inside a target
		if strings.EqualFold(entry, current.Data.DomainName()) {
			add(Target{TenantID: currentID, Domain: current.Data.DomainName()})
			continue
		}
		it := s.Client.Tenants.ListAll(ctx, tenants.ListOptions{
			Domain:            entry,
			PaginationOptions: pagination.PaginationOptions{PageSize: 2},
		})
		found := false
		for item, err := range it.Items() {
			if err != nil {
				return nil, fmt.Errorf("failed to look up tenant by domain %q: %w", entry, err)
			}
			add(targetFromTenant(item))
			found = true
			break
		}
		if !found && !containsFold(expected, entry) {
			return nil, fmt.Errorf("no tenant found with domain %q", entry)
		}
	}

	if spec.Selector != nil {
		it := s.Client.Tenants.ListAll(ctx, tenants.ListOptions{
			Company:           spec.Selector.Company,
			PaginationOptions: pagination.PaginationOptions{PageSize: 100},
		})
		count := 0
		for item, err := range it.Items() {
			if err != nil {
				return nil, fmt.Errorf("failed to list tenants for selector: %w", err)
			}
			if !matchesDomainGlob(spec.Selector.Domain, item.Domain()) {
				continue
			}
			add(targetFromTenant(item))
			count++
		}
		if count == 0 && len(expected) == 0 {
			fmt.Printf("⚠️  targets.selector matched no tenants\n")
		}
	}

	if len(targets) == 0 && len(expected) == 0 {
		return nil, errNoTargets
	}
	return targets, nil
}

// errNoTargets is returned when the targets section selects no tenant
var errNoTargets = errors.New("targets did not match any tenant")

// containsFold reports whether the list has the value, ignoring case
func containsFold(list []string, value string) bool {
	return slices.ContainsFunc(list, func(item string) bool { return strings.EqualFold(item, value) })
}

// newTargetDomains returns the domains of the child tenants of the tenants
// section which the targets select but which are not among the resolved
// targets: the ones the tenants section still has to create
func newTargetDomains(spec *TargetsSpec, children []ChildTenantSpec, resolved []Target) []string {
	if !spec.HasRemoteSelection() {
		return nil
	}
	var domains []string
	for _, child := range children {
		known := slices.ContainsFunc(resolved, func(target Target) bool {
			return strings.EqualFold(target.Domain, child.Domain) || (child.ID != "" && target.TenantID == child.ID)
		})
		selected := spec.AllChildren || containsFold(trimAll(spec.Tenants), child.Domain)
		if selector := spec.Selector; selector != nil && !selected {
			selected = matchesDomainGlob(selector.Domain, child.Domain) &&
				(selector.Company == "" || selector.Company == child.Company)
		}
		if selected && !known {
			domains = append(domains, child.Domain)
		}
	}
	return domains
}

// trimAll returns the values without surrounding white space
func trimAll(values []string) []string {
	trimmed := make([]string, len(values))
	for i, value := range values {
		trimmed[i] = strings.TrimSpace(value)
	}
	return trimmed
}

// listChildTenants lists the child tenants of a parent tenant
func (s *Syncer) listChildTenants(ctx context.Context, parentID string) ([]jsonmodels.Tenant, error) {
	it := s.Client.Tenants.ListAll(ctx, tenants.ListOptions{
		Parent:            parentID,
		PaginationOptions: pagination.PaginationOptions{PageSize: 100},
	})
	var children []jsonmodels.Tenant
	for item, err := range it.Items() {
		if err != nil {
			return nil, fmt.Errorf("failed to list child tenants of %s: %w", parentID, err)
		}
		children = append(children, item)
	}
	return children, nil
}

// dryRunTargets returns placeholder targets describing the selection without
// resolving it (dry-run mode performs no API calls)
func dryRunTargets(spec *TargetsSpec) []Target {
	if !spec.HasRemoteSelection() {
		return []Target{{Current: true, Selected: spec.selectsCurrent()}}
	}

	var targets []Target
	if spec.IncludesCurrent() {
		targets = append(targets, Target{Current: true, Selected: true, TenantID: "current tenant"})
	}
	if spec.AllChildren {
		targets = append(targets, Target{TenantID: "all child tenants"})
	}
	for _, entry := range spec.Tenants {
		if entry = strings.TrimSpace(entry); entry != "" {
			targets = append(targets, Target{TenantID: entry})
		}
	}
	if spec.Selector != nil {
		criteria := make([]string, 0, 2)
		if spec.Selector.Domain != "" {
			criteria = append(criteria, "domain="+spec.Selector.Domain)
		}
		if spec.Selector.Company != "" {
			criteria = append(criteria, "company="+spec.Selector.Company)
		}
		targets = append(targets, Target{TenantID: "tenants matching " + strings.Join(criteria, ",")})
	}
	return targets
}

// isDomainReference reports whether a targets entry refers to a tenant by
// domain (rather than by ID). Tenant IDs cannot contain dots.
func isDomainReference(entry string) bool {
	return strings.Contains(entry, ".")
}

// matchesDomainGlob matches a tenant domain against a glob pattern.
// An empty pattern matches everything.
func matchesDomainGlob(pattern, domain string) bool {
	if pattern == "" {
		return true
	}
	matched, err := path.Match(pattern, domain)
	if err != nil {
		// Invalid pattern: fall back to an exact comparison
		return pattern == domain
	}
	return matched
}
