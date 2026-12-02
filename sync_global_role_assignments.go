package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/pagination"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/usergroups"
	groupusers "github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/usergroups/users"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/users"
)

// adminsGlobalRole is the built-in global role with full access. A rule
// never leaves the tenant without an enabled member of it.
const adminsGlobalRole = "admins"

// maxReportedUsers is the number of user names listed per change in the
// report; the rest are counted
const maxReportedUsers = 10

// SyncGlobalRoleAssignments applies the rules of the globalRoleAssignments
// section: each rule adds global roles to (or removes them from) the users
// matching its selector. The section runs after the users section, so users
// created in the same run are matched like any other user.
//
// The rules are applied in order to an in-memory model of the tenant, so a
// rule sees what the rules before it changed; only the difference between
// the model and the tenant is written, and each change is reported by the
// last rule which made it. A dry run builds the same model (including the
// users and global roles the users section would create) and writes nothing.
func (s *Syncer) SyncGlobalRoleAssignments(ctx context.Context, rules []GlobalRoleAssignmentSpec, globalRoles []GlobalRoleSpec, userSpecs []UserSpec) error {
	if len(rules) == 0 {
		return nil
	}
	if s.DryRun && s.dryRunReader() == nil {
		// The tenant cannot be read: list the rules without comparing them
		for _, rule := range rules {
			s.record(SectionGlobalRoleAssignments, rule.Name, ActionPlanned, plannedRuleDetail(rule), nil)
		}
		return nil
	}

	model, err := s.loadRoleModel(ctx, rules, globalRoles, userSpecs)
	if err != nil {
		for _, rule := range rules {
			s.record(SectionGlobalRoleAssignments, rule.Name, ActionFailed, "read users and global roles", err)
		}
		return nil
	}

	outcomes := make([]ruleOutcome, len(rules))
	for i, rule := range rules {
		outcomes[i] = model.apply(ctx, s, i, rule)
	}
	for _, change := range model.netChanges() {
		outcomes[change.rule].changes = append(outcomes[change.rule].changes, change)
	}
	for i, rule := range rules {
		s.finishRule(ctx, model, rule, outcomes[i])
	}
	return nil
}

// plannedRuleDetail describes a rule in a dry run which cannot read the
// tenant
func plannedRuleDetail(rule GlobalRoleAssignmentSpec) string {
	var parts []string
	if len(rule.Add) > 0 {
		parts = append(parts, "add "+strings.Join(rule.Add, ", "))
	}
	if len(rule.Remove) > 0 {
		parts = append(parts, "remove "+strings.Join(rule.Remove, ", "))
	}
	return strings.Join(parts, "; ") + " for the matching users"
}

// roleModelUser is a user of the tenant and the global roles (of those the
// rules refer to) it has
type roleModelUser struct {
	id, userName, email, self string
	enabled                   bool
	roles                     map[string]bool
}

// roleChange is a global role added to or removed from a user
type roleChange struct {
	user *roleModelUser
	role string
	add  bool
	// rule is the index of the rule which made the change
	rule int
}

// roleModel is the in-memory model of the users and their global roles
type roleModel struct {
	users []*roleModelUser
	// roleIDs are the IDs of the global roles by name; a role which the
	// globalRoles section would create in a dry run has an empty ID
	roleIDs map[string]string
	// allRoles are the names of all global roles of the tenant (for
	// suggestions)
	allRoles []string
	// declared are the present users entries of the manifest, and absent
	// the users with state absent, by lower-case userName
	declared map[string]UserSpec
	absent   map[string]bool
	// initial is the role membership before the rules ran, and last the
	// index of the last rule which changed it, by user and role
	initial map[*roleModelUser]map[string]bool
	last    map[*roleModelUser]map[string]int
	// syncUser is the user running the sync, looked up for the first rule
	// which removes a role
	syncUser *syncUserCache
}

// loadRoleModel reads the users of the tenant and their memberships of the
// global roles the rules refer to. In a dry run the users and roles the
// earlier sections would create or assign are added.
func (s *Syncer) loadRoleModel(ctx context.Context, rules []GlobalRoleAssignmentSpec, globalRoles []GlobalRoleSpec, userSpecs []UserSpec) (*roleModel, error) {
	client := s.readClient()
	model := &roleModel{
		roleIDs:  map[string]string{},
		declared: map[string]UserSpec{},
		absent:   map[string]bool{},
		initial:  map[*roleModelUser]map[string]bool{},
		last:     map[*roleModelUser]map[string]int{},
		syncUser: &syncUserCache{},
	}
	for _, spec := range userSpecs {
		key := strings.ToLower(spec.Username)
		if spec.Absent() {
			model.absent[key] = true
		} else {
			model.declared[key] = spec
		}
	}

	groups := client.UserGroups.ListAll(ctx, usergroups.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
	})
	for group, err := range groups.Items() {
		if err != nil {
			return nil, fmt.Errorf("list global roles: %w", err)
		}
		model.roleIDs[group.Name()] = group.ID()
		model.allRoles = append(model.allRoles, group.Name())
	}
	if s.DryRun {
		// Global roles the globalRoles section would create
		for _, role := range globalRoles {
			if _, ok := model.roleIDs[role.Name]; !ok && !role.Absent() {
				model.roleIDs[role.Name] = ""
			}
		}
	}

	byID := map[string]*roleModelUser{}
	list := client.Users.ListAll(ctx, users.ListOptions{
		PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
	})
	for user, err := range list.Items() {
		if err != nil {
			return nil, fmt.Errorf("list users: %w", err)
		}
		u := &roleModelUser{
			id:       user.ID(),
			userName: user.UserName(),
			email:    user.Email(),
			self:     user.Self(),
			enabled:  user.Enabled(),
			roles:    map[string]bool{},
		}
		if u.userName == "" {
			u.userName = u.id
		}
		model.users = append(model.users, u)
		byID[strings.ToLower(u.id)] = u
	}

	// Memberships of the roles the rules refer to (unknown roles fail the
	// rules which use them)
	var referenced []string
	for _, rule := range rules {
		for _, name := range rule.RoleNames() {
			if !slices.Contains(referenced, name) {
				referenced = append(referenced, name)
			}
		}
	}
	for _, name := range referenced {
		id := model.roleIDs[name]
		if id == "" {
			continue
		}
		members := client.UserGroups.Users.ListAll(ctx, groupusers.ListOptions{
			GroupID:           id,
			PaginationOptions: pagination.PaginationOptions{PageSize: 2000},
		})
		for member, err := range members.Items() {
			if err != nil {
				return nil, fmt.Errorf("list the users of global role %q: %w", name, err)
			}
			// Members which are not listed (device and service users) are
			// never selected
			if u, ok := byID[strings.ToLower(member.ID())]; ok {
				u.roles[name] = true
			}
		}
	}

	if s.DryRun && s.dryRunPending != nil {
		// Users the users section would create, and the changes it would
		// make to existing users
		for _, planned := range s.dryRunPending.users {
			u, ok := byID[strings.ToLower(planned.userName)]
			if !ok {
				u = &roleModelUser{id: planned.userName, userName: planned.userName, roles: map[string]bool{}}
				model.users = append(model.users, u)
				byID[strings.ToLower(planned.userName)] = u
			}
			if planned.email != "" {
				u.email = planned.email
			}
			u.enabled = planned.enabled
			for _, role := range planned.globalRoles {
				if slices.Contains(referenced, role) {
					u.roles[role] = true
				}
			}
			for _, role := range planned.removedGlobalRoles {
				delete(u.roles, role)
			}
		}
	}

	sort.SliceStable(model.users, func(i, j int) bool {
		return strings.ToLower(model.users[i].userName) < strings.ToLower(model.users[j].userName)
	})
	for _, u := range model.users {
		initial := make(map[string]bool, len(u.roles))
		for role, member := range u.roles {
			initial[role] = member
		}
		model.initial[u] = initial
	}
	return model, nil
}

// ruleOutcome is the result of evaluating a rule
type ruleOutcome struct {
	matched int
	// kept are the roles a rule would remove but which stay, by reason
	kept []string
	// changes are the changes of the tenant reported by the rule
	changes []roleChange
	failure string
	err     error
}

// errRuleUnknownRole is returned for a rule which refers to a global role
// that does not exist
var errRuleUnknownRole = errors.New("global role does not exist")

// apply evaluates the rule against the model and updates the model. A rule
// which fails changes nothing.
func (m *roleModel) apply(ctx context.Context, s *Syncer, index int, rule GlobalRoleAssignmentSpec) ruleOutcome {
	var outcome ruleOutcome
	for _, name := range rule.RoleNames() {
		if _, ok := m.roleIDs[name]; !ok {
			outcome.err = fmt.Errorf("%w: %q%s", errRuleUnknownRole, name, didYouMean(suggestNames(name, m.allRoles, 3)))
			return outcome
		}
	}
	selector, err := compileSelector(rule.Users)
	if err != nil {
		outcome.err = err
		return outcome
	}
	if len(rule.Remove) > 0 {
		// The user running the sync must be known before removing roles
		if err := m.syncUser.load(ctx, s); err != nil {
			outcome.err = err
			return outcome
		}
	}

	var changes []roleChange
	keptSync, keptListed, keptExact := map[string][]string{}, map[string][]string{}, map[string][]string{}
	changedUsers := map[*roleModelUser]bool{}
	for _, u := range m.users {
		if m.absent[strings.ToLower(u.userName)] || !selector.matches(u, m) {
			continue
		}
		outcome.matched++
		declared := m.declared[strings.ToLower(u.userName)]
		for _, role := range rule.Add {
			switch {
			case u.roles[role]:
			case declared.GlobalRoles.Exact() && !slices.Contains(declared.GlobalRoles.Items, role):
				// The users section would remove it again on every run
				keptExact[role] = append(keptExact[role], u.userName)
			default:
				changes = append(changes, roleChange{user: u, role: role, add: true, rule: index})
				changedUsers[u] = true
			}
		}
		for _, role := range rule.Remove {
			if !u.roles[role] {
				continue
			}
			switch {
			case m.isSyncUser(u):
				keptSync[role] = append(keptSync[role], u.userName)
			case slices.Contains(declared.GlobalRoles.Items, role):
				keptListed[role] = append(keptListed[role], u.userName)
			default:
				changes = append(changes, roleChange{user: u, role: role, rule: index})
				changedUsers[u] = true
			}
		}
	}
	for _, role := range rule.Add {
		if names := keptExact[role]; len(names) > 0 {
			outcome.kept = append(outcome.kept, fmt.Sprintf("not added %s to %d whose users[].globalRoles have mode exact without it (%s)", role, len(names), joinUserNames(names)))
		}
	}
	for _, role := range rule.Remove {
		if names := keptSync[role]; len(names) > 0 {
			outcome.kept = append(outcome.kept, fmt.Sprintf("kept %s on the user running the sync (%s)", role, strings.Join(names, ", ")))
		}
		if names := keptListed[role]; len(names) > 0 {
			outcome.kept = append(outcome.kept, fmt.Sprintf("kept %s on %d listing it in users[].globalRoles (%s)", role, len(names), joinUserNames(names)))
		}
	}

	if rule.MaxUsers != nil && len(changedUsers) > *rule.MaxUsers {
		outcome.err = fmt.Errorf("the rule would change %d users, more than maxUsers %d: nothing was changed", len(changedUsers), *rule.MaxUsers)
		return outcome
	}
	if slices.Contains(rule.Remove, adminsGlobalRole) && m.enabledAdmins(nil) > 0 && m.enabledAdmins(changes) == 0 {
		outcome.err = fmt.Errorf("the rule would leave no enabled user with the global role %q: nothing was changed", adminsGlobalRole)
		return outcome
	}

	for _, change := range changes {
		change.user.roles[change.role] = change.add
		if m.last[change.user] == nil {
			m.last[change.user] = map[string]int{}
		}
		m.last[change.user][change.role] = index
	}
	return outcome
}

// enabledAdmins counts the enabled members of admins after the changes
func (m *roleModel) enabledAdmins(changes []roleChange) int {
	removed := map[*roleModelUser]bool{}
	for _, change := range changes {
		if change.role == adminsGlobalRole && !change.add {
			removed[change.user] = true
		}
	}
	count := 0
	for _, u := range m.users {
		if u.enabled && u.roles[adminsGlobalRole] && !removed[u] {
			count++
		}
	}
	return count
}

// isSyncUser reports whether the user is the one running the sync (the
// user is looked up before a rule removes roles)
func (m *roleModel) isSyncUser(u *roleModelUser) bool {
	c := m.syncUser
	return c.loaded && c.err == nil && (isSameUser(u.id, c.id) || isSameUser(u.userName, c.userName) || isSameUser(u.userName, c.id))
}

// netChanges returns the memberships which differ from the tenant after all
// rules ran, each attributed to the last rule which changed it
func (m *roleModel) netChanges() []roleChange {
	var changes []roleChange
	for _, u := range m.users {
		roles := make([]string, 0, len(m.last[u]))
		for role := range m.last[u] {
			roles = append(roles, role)
		}
		sort.Strings(roles)
		for _, role := range roles {
			if u.roles[role] != m.initial[u][role] {
				changes = append(changes, roleChange{user: u, role: role, add: u.roles[role], rule: m.last[u][role]})
			}
		}
	}
	return changes
}

// finishRule writes the changes reported by a rule (unless in a dry run) and
// records the result
func (s *Syncer) finishRule(ctx context.Context, m *roleModel, rule GlobalRoleAssignmentSpec, outcome ruleOutcome) {
	if outcome.err != nil {
		s.record(SectionGlobalRoleAssignments, rule.Name, ActionFailed, outcome.failure, outcome.err)
		return
	}
	details := []string{fmt.Sprintf("%d %s matched", outcome.matched, plural(outcome.matched, "user", "users"))}

	// Group the changes by role, adds first, in the order of the rule
	var errs []error
	for _, add := range []bool{true, false} {
		roles, verb, done, preposition := rule.Remove, "remove", "removed", "from"
		if add {
			roles, verb, done, preposition = rule.Add, "add", "added", "to"
		}
		reported := done
		if s.DryRun {
			reported = verb
		}
		for _, role := range roles {
			var names []string
			for _, change := range outcome.changes {
				if change.role != role || change.add != add {
					continue
				}
				if !s.DryRun {
					if err := s.writeRoleChange(ctx, m, change); err != nil {
						errs = append(errs, fmt.Errorf("%s %s %s %s: %w", verb, role, preposition, change.user.userName, err))
						continue
					}
				}
				names = append(names, change.user.userName)
			}
			if len(names) > 0 {
				details = append(details, fmt.Sprintf("%s %s %s %d (%s)", reported, role, preposition, len(names), joinUserNames(names)))
			}
		}
	}
	details = append(details, outcome.kept...)

	detail := strings.Join(details, "; ")
	switch {
	case len(errs) > 0:
		s.record(SectionGlobalRoleAssignments, rule.Name, ActionFailed, detail, errors.Join(errs...))
	case len(outcome.changes) == 0:
		s.record(SectionGlobalRoleAssignments, rule.Name, ActionUnchanged, detail, nil)
	default:
		s.record(SectionGlobalRoleAssignments, rule.Name, s.writeAction(ActionUpdated), detail, nil)
	}
}

// writeRoleChange adds the user to or removes it from the global role
func (s *Syncer) writeRoleChange(ctx context.Context, m *roleModel, change roleChange) error {
	groupID := m.roleIDs[change.role]
	if change.add {
		result := s.Client.UserGroups.Users.AssignUser(ctx, groupusers.AssignUserOptions{GroupID: groupID}, map[string]any{
			"user": map[string]any{"self": change.user.self},
		})
		return result.Err
	}
	result := s.Client.UserGroups.Users.UnassignUser(ctx, groupusers.UnassignUserOptions{GroupID: groupID, UserID: change.user.id})
	return result.Err
}

// joinUserNames lists the first user names and counts the rest
func joinUserNames(names []string) string {
	if len(names) <= maxReportedUsers {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:maxReportedUsers], ", "), len(names)-maxReportedUsers)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// userSelector is a compiled UserSelectorSpec
type userSelector struct {
	spec                       *UserSelectorSpec
	userNames, emails, exclude []*regexp.Regexp
}

func compileSelector(spec *UserSelectorSpec) (*userSelector, error) {
	if spec == nil {
		spec = &UserSelectorSpec{}
	}
	selector := &userSelector{spec: spec}
	compile := func(patterns []string) ([]*regexp.Regexp, error) {
		var out []*regexp.Regexp
		for _, pattern := range patterns {
			re, err := compileGlob(pattern)
			if err != nil {
				return nil, err
			}
			out = append(out, re)
		}
		return out, nil
	}
	var err error
	if selector.userNames, err = compile(spec.UserName); err != nil {
		return nil, err
	}
	if selector.emails, err = compile(spec.Email); err != nil {
		return nil, err
	}
	if selector.exclude, err = compile(spec.Exclude); err != nil {
		return nil, err
	}
	return selector, nil
}

// matches reports whether the user matches every criterion of the selector
func (sel *userSelector) matches(u *roleModelUser, m *roleModel) bool {
	spec := sel.spec
	if len(spec.HasGlobalRole) > 0 && !slices.ContainsFunc(spec.HasGlobalRole, func(r string) bool { return u.roles[r] }) {
		return false
	}
	for _, role := range spec.HasAllGlobalRoles {
		if !u.roles[role] {
			return false
		}
	}
	for _, role := range spec.LacksGlobalRole {
		if u.roles[role] {
			return false
		}
	}
	if len(sel.userNames) > 0 && !matchesAny(sel.userNames, u.userName) {
		return false
	}
	if len(sel.emails) > 0 && !matchesAny(sel.emails, u.email) {
		return false
	}
	if spec.Enabled != nil && u.enabled != *spec.Enabled {
		return false
	}
	if spec.Declared != nil {
		_, declared := m.declared[strings.ToLower(u.userName)]
		if declared != *spec.Declared {
			return false
		}
	}
	return !matchesAny(sel.exclude, u.userName)
}

func matchesAny(patterns []*regexp.Regexp, value string) bool {
	for _, re := range patterns {
		if re.MatchString(value) {
			return true
		}
	}
	return false
}

// pendingUser is a user the users section of a dry run would create or
// change
type pendingUser struct {
	userName, email string
	enabled         bool
	// globalRoles are the global roles the user would be given, and
	// removedGlobalRoles the ones it would lose (mode exact)
	globalRoles, removedGlobalRoles []string
}

// recordPendingUser keeps the planned state of a user in a dry run, so the
// globalRoleAssignments section can match it
func (s *Syncer) recordPendingUser(spec UserSpec, plan userPlan) {
	pending := s.pending()
	if pending.users == nil {
		pending.users = map[string]pendingUser{}
	}
	email := spec.Email
	if !plan.exists {
		email = spec.CreateEmail()
	}
	pending.users[strings.ToLower(spec.Username)] = pendingUser{
		userName:           spec.Username,
		email:              email,
		enabled:            spec.IsEnabled(),
		globalRoles:        plan.globalRoles,
		removedGlobalRoles: userGroupNames(plan.removeGlobalRoles),
	}
}
