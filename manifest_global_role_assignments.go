package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// GlobalRoleAssignmentSpec is a rule which adds global roles to (or removes
// them from) every user matching a selector, without naming the users. Rules
// run after the users section, in the order they are written.
type GlobalRoleAssignmentSpec struct {
	Name string `yaml:"name" json:"name" jsonschema:"description=Unique label of the rule, used in the report,example=admins are auditors"`

	// Users selects the users the rule changes
	Users *UserSelectorSpec `yaml:"users" json:"users" jsonschema:"description=Selects the users the rule changes: all criteria must match and any value of a list may match; {} selects every user. Device users are never selected and users with state absent in the users section are left out"`

	Add    []string `yaml:"add" json:"add,omitempty" jsonschema:"description=Global roles given to the selected users,example=Auditors"`
	Remove []string `yaml:"remove" json:"remove,omitempty" jsonschema:"description=Global roles taken from the selected users (never from the user running the sync, and never a role the user's own users entry lists in globalRoles),example=Legacy operators"`

	// MaxUsers fails the rule when it would change more users
	MaxUsers *int `yaml:"maxUsers" json:"maxUsers,omitempty" jsonschema:"description=Fail the rule without changing anyone when it would change the global roles of more users than this (guards against a selector which is wider than intended),minimum=1"`
}

// UserSelectorSpec selects users by their global roles and profile. All
// criteria must match (AND); within a list any value may match (OR).
type UserSelectorSpec struct {
	HasGlobalRole     []string `yaml:"hasGlobalRole" json:"hasGlobalRole,omitempty" jsonschema:"description=Users who have any of these global roles"`
	HasAllGlobalRoles []string `yaml:"hasAllGlobalRoles" json:"hasAllGlobalRoles,omitempty" jsonschema:"description=Users who have all of these global roles"`
	LacksGlobalRole   []string `yaml:"lacksGlobalRole" json:"lacksGlobalRole,omitempty" jsonschema:"description=Users who have none of these global roles"`
	UserName          []string `yaml:"userName" json:"userName,omitempty" jsonschema:"description=Users whose userName matches any of these glob patterns (*, ? and [...], case-insensitive),example=*@example.com"`
	Email             []string `yaml:"email" json:"email,omitempty" jsonschema:"description=Users whose email matches any of these glob patterns (*, ? and [...], case-insensitive),example=*@example.com"`
	Enabled           *bool    `yaml:"enabled" json:"enabled,omitempty" jsonschema:"description=Users with this account state"`
	Declared          *bool    `yaml:"declared" json:"declared,omitempty" jsonschema:"description=true: only users declared in the users section of the manifest; false: only users who are not"`
	Exclude           []string `yaml:"exclude" json:"exclude,omitempty" jsonschema:"description=Leave out users whose userName matches any of these glob patterns,example=svc-*"`
}

// roleNames returns the global roles the selector refers to
func (u *UserSelectorSpec) roleNames() []string {
	if u == nil {
		return nil
	}
	return slices.Concat(u.HasGlobalRole, u.HasAllGlobalRoles, u.LacksGlobalRole)
}

// RoleNames returns every global role the rule refers to
func (g GlobalRoleAssignmentSpec) RoleNames() []string {
	var names []string
	for _, name := range slices.Concat(g.Users.roleNames(), g.Add, g.Remove) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// compileGlob translates a glob pattern (*, ? and [...]) into a
// case-insensitive regular expression matching the whole value
func compileGlob(pattern string) (*regexp.Regexp, error) {
	if strings.TrimSpace(pattern) == "" {
		return nil, fmt.Errorf("empty pattern")
	}
	var b strings.Builder
	b.WriteString("(?i)^")
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			end := strings.IndexByte(pattern[i+1:], ']')
			if end < 0 {
				return nil, fmt.Errorf("invalid pattern %q: unclosed [", pattern)
			}
			class := pattern[i+1 : i+1+end]
			if class == "" {
				return nil, fmt.Errorf("invalid pattern %q: empty []", pattern)
			}
			if class[0] == '!' {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 1
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// validateGlobalRoleAssignments checks the rules of the
// globalRoleAssignments section. absent are the global roles with state
// absent in globalRoles: they can not be added.
func validateGlobalRoleAssignments(rules []GlobalRoleAssignmentSpec, absent map[string]bool) []string {
	var errs []string
	names := map[string]bool{}
	for i, rule := range rules {
		prefix := fmt.Sprintf("globalRoleAssignments[%d]", i)
		switch name := strings.TrimSpace(rule.Name); {
		case name == "":
			errs = append(errs, prefix+": name is required")
		case names[name]:
			errs = append(errs, fmt.Sprintf("%s: duplicate rule name %q", prefix, name))
		default:
			names[name] = true
		}
		if rule.Users == nil {
			errs = append(errs, prefix+": users is required (use users: {} to select every user)")
		}
		if len(rule.Add) == 0 && len(rule.Remove) == 0 {
			errs = append(errs, prefix+": add or remove is required")
		}
		for j, role := range rule.Add {
			switch {
			case strings.TrimSpace(role) == "":
				errs = append(errs, fmt.Sprintf("%s.add[%d]: global role must not be empty", prefix, j))
			case absent[role]:
				errs = append(errs, fmt.Sprintf("%s.add[%d]: global role %q has state absent in globalRoles", prefix, j, role))
			case slices.Contains(rule.Remove, role):
				errs = append(errs, fmt.Sprintf("%s.add[%d]: global role %q is also in remove", prefix, j, role))
			}
		}
		for j, role := range rule.Remove {
			if strings.TrimSpace(role) == "" {
				errs = append(errs, fmt.Sprintf("%s.remove[%d]: global role must not be empty", prefix, j))
			}
		}
		if rule.MaxUsers != nil && *rule.MaxUsers < 1 {
			errs = append(errs, prefix+": maxUsers must be at least 1")
		}
		errs = append(errs, rule.Users.validate(prefix+".users")...)
	}
	return errs
}

func (u *UserSelectorSpec) validate(prefix string) []string {
	if u == nil {
		return nil
	}
	var errs []string
	roleLists := []struct {
		field string
		roles []string
	}{
		{"hasGlobalRole", u.HasGlobalRole},
		{"hasAllGlobalRoles", u.HasAllGlobalRoles},
		{"lacksGlobalRole", u.LacksGlobalRole},
	}
	for _, list := range roleLists {
		for j, role := range list.roles {
			if strings.TrimSpace(role) == "" {
				errs = append(errs, fmt.Sprintf("%s.%s[%d]: global role must not be empty", prefix, list.field, j))
			}
		}
	}
	patternLists := []struct {
		field    string
		patterns []string
	}{
		{"userName", u.UserName},
		{"email", u.Email},
		{"exclude", u.Exclude},
	}
	for _, list := range patternLists {
		for j, pattern := range list.patterns {
			if _, err := compileGlob(pattern); err != nil {
				errs = append(errs, fmt.Sprintf("%s.%s[%d]: %v", prefix, list.field, j, err))
			}
		}
	}
	return errs
}
