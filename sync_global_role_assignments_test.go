package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roleTenant is a fake tenant with users and global roles whose memberships
// change when the sync assigns or unassigns users
type roleTenant struct {
	f       *fakeC8y
	mu      sync.Mutex
	users   []map[string]any
	roleIDs map[string]string
	members map[string]map[string]bool // role ID -> user IDs
}

type fakeTenantUser struct {
	name    string
	email   string
	enabled bool
	roles   []string
}

// newRoleTenant serves the users and global roles. The user running the sync
// is "tenant-sync".
func newRoleTenant(t *testing.T, roles []string, users ...fakeTenantUser) *roleTenant {
	f := newFakeC8y(t)
	rt := &roleTenant{f: f, roleIDs: map[string]string{}, members: map[string]map[string]bool{}}
	fakeCurrentUser(f, "tenant-sync")

	var groups []map[string]any
	for i, name := range roles {
		id := string(rune('1' + i))
		rt.roleIDs[name] = id
		rt.members[id] = map[string]bool{}
		groups = append(groups, map[string]any{"id": id, "name": name})
		f.Handle("GET /user/t123/groups/"+id+"/users", func(w http.ResponseWriter, r *http.Request) {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			var ids []string
			for userID := range rt.members[id] {
				ids = append(ids, userID)
			}
			sort.Strings(ids)
			references := []map[string]any{}
			for _, userID := range ids {
				references = append(references, map[string]any{"user": map[string]any{"id": userID, "userName": userID}})
			}
			writeJSON(w, http.StatusOK, map[string]any{"references": references, "statistics": stats()})
		})
		f.Handle("POST /user/t123/groups/"+id+"/users", func(w http.ResponseWriter, r *http.Request) {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			var body struct {
				User struct {
					Self string `json:"self"`
				} `json:"user"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			self := body.User.Self
			rt.members[id][self[strings.LastIndex(self, "/")+1:]] = true
			writeJSON(w, http.StatusCreated, map[string]any{"user": map[string]any{"self": self}})
		})
	}
	f.JSON("GET /user/t123/groups", http.StatusOK, map[string]any{"groups": groups, "statistics": stats()})

	for _, u := range users {
		user := map[string]any{"id": u.name, "userName": u.name, "email": u.email, "enabled": u.enabled, "self": "http://example/user/t123/users/" + u.name}
		rt.users = append(rt.users, user)
		for _, role := range u.roles {
			rt.members[rt.roleIDs[role]][u.name] = true
		}
		for _, role := range roles {
			id, userName := rt.roleIDs[role], u.name
			f.Handle("DELETE /user/t123/groups/"+id+"/users/"+userName, func(w http.ResponseWriter, r *http.Request) {
				rt.mu.Lock()
				defer rt.mu.Unlock()
				delete(rt.members[id], userName)
				w.WriteHeader(http.StatusNoContent)
			})
		}
	}
	f.Handle("GET /user/t123/users", func(w http.ResponseWriter, r *http.Request) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"users": rt.users, "statistics": stats()})
	})
	return rt
}

// has reports whether the user has the global role
func (rt *roleTenant) has(user, role string) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.members[rt.roleIDs[role]][user]
}

// writes returns the number of assign and unassign requests
func (rt *roleTenant) writes() int {
	return len(rt.f.Requests(http.MethodPost, "/user/t123/groups/")) + len(rt.f.Requests(http.MethodDelete, "/user/t123/groups/"))
}

// ruleResults returns the results of the section by rule name
func ruleResults(t *testing.T, s *Syncer) map[string]ChangeResult {
	t.Helper()
	out := map[string]ChangeResult{}
	for _, r := range s.Results {
		if r.Section == SectionGlobalRoleAssignments {
			out[r.Item] = r
		}
	}
	return out
}

func TestGlobalRoleAssignmentsAddByRole(t *testing.T) {
	rt := newRoleTenant(t, []string{"admins", "Auditors", "readers"},
		fakeTenantUser{name: "alice", enabled: true, roles: []string{"admins"}},
		fakeTenantUser{name: "bob", enabled: true, roles: []string{"admins", "Auditors"}},
		fakeTenantUser{name: "carol", enabled: true, roles: []string{"readers"}},
	)
	s := newFakeSyncer(t, rt.f)
	rules := []GlobalRoleAssignmentSpec{{
		Name:  "admins are auditors",
		Users: &UserSelectorSpec{HasGlobalRole: []string{"admins"}},
		Add:   []string{"Auditors"},
	}}

	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
	r := resultFor(t, s, SectionGlobalRoleAssignments)
	require.NoError(t, r.Err)
	assert.Equal(t, ActionUpdated, r.Action)
	assert.Equal(t, "2 users matched; added Auditors to 1 (alice)", r.Detail)
	assert.True(t, rt.has("alice", "Auditors"))
	assert.False(t, rt.has("carol", "Auditors"))

	// A second run changes nothing
	writes := rt.writes()
	s = newFakeSyncer(t, rt.f)
	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
	r = resultFor(t, s, SectionGlobalRoleAssignments)
	assert.Equal(t, ActionUnchanged, r.Action)
	assert.Equal(t, "2 users matched", r.Detail)
	assert.Equal(t, writes, rt.writes())
}

func TestGlobalRoleAssignmentsSelectorCriteria(t *testing.T) {
	yes, no := true, false
	users := []fakeTenantUser{
		{name: "ann@example.com", email: "ann@example.com", enabled: true, roles: []string{"readers", "Operators"}},
		{name: "ben@example.com", email: "ben@example.com", enabled: false, roles: []string{"readers"}},
		{name: "svc-ops", email: "ops@example.com", enabled: true, roles: []string{"Operators"}},
		{name: "cat@other.org", email: "cat@other.org", enabled: true},
	}
	testCases := []struct {
		name     string
		selector UserSelectorSpec
		expected []string
	}{
		{"every user", UserSelectorSpec{}, []string{"ann@example.com", "ben@example.com", "cat@other.org", "svc-ops"}},
		{"hasGlobalRole any", UserSelectorSpec{HasGlobalRole: []string{"readers", "Operators"}}, []string{"ann@example.com", "ben@example.com", "svc-ops"}},
		{"hasAllGlobalRoles", UserSelectorSpec{HasAllGlobalRoles: []string{"readers", "Operators"}}, []string{"ann@example.com"}},
		{"lacksGlobalRole", UserSelectorSpec{LacksGlobalRole: []string{"readers"}}, []string{"cat@other.org", "svc-ops"}},
		{"userName glob ignores case", UserSelectorSpec{UserName: []string{"*@EXAMPLE.com"}}, []string{"ann@example.com", "ben@example.com"}},
		{"email glob", UserSelectorSpec{Email: []string{"*@example.com"}}, []string{"ann@example.com", "ben@example.com", "svc-ops"}},
		{"enabled", UserSelectorSpec{Enabled: &no}, []string{"ben@example.com"}},
		{"exclude", UserSelectorSpec{Email: []string{"*@example.com"}, Exclude: []string{"svc-*"}}, []string{"ann@example.com", "ben@example.com"}},
		{"declared", UserSelectorSpec{Declared: &yes}, []string{"cat@other.org"}},
		{"not declared", UserSelectorSpec{Declared: &no, Enabled: &yes}, []string{"ann@example.com", "svc-ops"}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			rt := newRoleTenant(t, []string{"readers", "Operators", "Marked"}, users...)
			s := newFakeSyncer(t, rt.f)
			selector := tc.selector
			rules := []GlobalRoleAssignmentSpec{{Name: "mark", Users: &selector, Add: []string{"Marked"}}}
			declared := []UserSpec{{Username: "cat@other.org"}}

			require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, declared))
			require.NoError(t, resultFor(t, s, SectionGlobalRoleAssignments).Err)
			var marked []string
			for _, u := range users {
				if rt.has(u.name, "Marked") {
					marked = append(marked, u.name)
				}
			}
			sort.Strings(marked)
			assert.Equal(t, tc.expected, marked)
		})
	}
}

func TestGlobalRoleAssignmentsRulesChainInOrder(t *testing.T) {
	rt := newRoleTenant(t, []string{"admins", "Auditors", "Reports"},
		fakeTenantUser{name: "alice", enabled: true, roles: []string{"admins"}},
	)
	s := newFakeSyncer(t, rt.f)
	rules := []GlobalRoleAssignmentSpec{
		{Name: "admins are auditors", Users: &UserSelectorSpec{HasGlobalRole: []string{"admins"}}, Add: []string{"Auditors"}},
		{Name: "auditors get reports", Users: &UserSelectorSpec{HasGlobalRole: []string{"Auditors"}}, Add: []string{"Reports"}},
	}
	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
	assert.True(t, rt.has("alice", "Auditors"))
	assert.True(t, rt.has("alice", "Reports"), "the second rule sees the role added by the first")
}

func TestGlobalRoleAssignmentsNetChangesOnly(t *testing.T) {
	// The first rule adds a role which the second removes again: nothing is
	// written, and neither rule reports a change
	rt := newRoleTenant(t, []string{"Temp"},
		fakeTenantUser{name: "alice", enabled: true},
	)
	s := newFakeSyncer(t, rt.f)
	rules := []GlobalRoleAssignmentSpec{
		{Name: "add", Users: &UserSelectorSpec{}, Add: []string{"Temp"}},
		{Name: "remove", Users: &UserSelectorSpec{}, Remove: []string{"Temp"}},
	}
	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
	results := ruleResults(t, s)
	assert.Equal(t, ActionUnchanged, results["add"].Action)
	assert.Equal(t, ActionUnchanged, results["remove"].Action)
	assert.Zero(t, rt.writes())
}

func TestGlobalRoleAssignmentsRemoveAndMove(t *testing.T) {
	rt := newRoleTenant(t, []string{"Legacy operators", "Operators"},
		fakeTenantUser{name: "alice", enabled: true, roles: []string{"Legacy operators"}},
		fakeTenantUser{name: "bob", enabled: true, roles: []string{"Legacy operators", "Operators"}},
	)
	s := newFakeSyncer(t, rt.f)
	rules := []GlobalRoleAssignmentSpec{{
		Name:   "move to new operators",
		Users:  &UserSelectorSpec{HasGlobalRole: []string{"Legacy operators"}},
		Add:    []string{"Operators"},
		Remove: []string{"Legacy operators"},
	}}
	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
	r := resultFor(t, s, SectionGlobalRoleAssignments)
	require.NoError(t, r.Err)
	assert.Equal(t, "2 users matched; added Operators to 1 (alice); removed Legacy operators from 2 (alice, bob)", r.Detail)
	for _, user := range []string{"alice", "bob"} {
		assert.True(t, rt.has(user, "Operators"))
		assert.False(t, rt.has(user, "Legacy operators"))
	}
}

func TestGlobalRoleAssignmentsNeverRemovesFromSyncUserOrListedRole(t *testing.T) {
	rt := newRoleTenant(t, []string{"Operators"},
		fakeTenantUser{name: "tenant-sync", enabled: true, roles: []string{"Operators"}},
		fakeTenantUser{name: "alice", enabled: true, roles: []string{"Operators"}},
		fakeTenantUser{name: "bob", enabled: true, roles: []string{"Operators"}},
	)
	s := newFakeSyncer(t, rt.f)
	rules := []GlobalRoleAssignmentSpec{{Name: "retire", Users: &UserSelectorSpec{}, Remove: []string{"Operators"}}}
	declared := []UserSpec{{Username: "alice", GlobalRoles: AdditiveList([]string{"Operators"}...)}}

	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, declared))
	r := resultFor(t, s, SectionGlobalRoleAssignments)
	require.NoError(t, r.Err)
	assert.Equal(t, "3 users matched; removed Operators from 1 (bob); kept Operators on the user running the sync (tenant-sync); kept Operators on 1 listing it in users[].globalRoles (alice)", r.Detail)
	assert.True(t, rt.has("tenant-sync", "Operators"))
	assert.True(t, rt.has("alice", "Operators"))
	assert.False(t, rt.has("bob", "Operators"))
}

func TestGlobalRoleAssignmentsNeverAddsRoleExcludedByExactUser(t *testing.T) {
	rt := newRoleTenant(t, []string{"readers", "operators"},
		fakeTenantUser{name: "alice", enabled: true},
		fakeTenantUser{name: "bob", enabled: true},
		fakeTenantUser{name: "carol", enabled: true},
	)
	s := newFakeSyncer(t, rt.f)
	rules := []GlobalRoleAssignmentSpec{{Name: "everyone reads", Users: &UserSelectorSpec{}, Add: []string{"readers"}}}
	declared := []UserSpec{
		// The users section would remove readers again on every run
		{Username: "alice", GlobalRoles: ExactList("operators")},
		// An exact list which names the role does not block it
		{Username: "bob", GlobalRoles: ExactList("operators", "readers")},
	}

	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, declared))
	r := resultFor(t, s, SectionGlobalRoleAssignments)
	require.NoError(t, r.Err)
	assert.Equal(t, "3 users matched; added readers to 2 (bob, carol); not added readers to 1 whose users[].globalRoles have mode exact without it (alice)", r.Detail)
	assert.False(t, rt.has("alice", "readers"))
	assert.True(t, rt.has("bob", "readers"))
	assert.True(t, rt.has("carol", "readers"))
}

func TestGlobalRoleAssignmentsSkipsAbsentUsers(t *testing.T) {
	rt := newRoleTenant(t, []string{"readers"},
		fakeTenantUser{name: "leaver", enabled: true},
		fakeTenantUser{name: "stayer", enabled: true},
	)
	s := newFakeSyncer(t, rt.f)
	rules := []GlobalRoleAssignmentSpec{{Name: "everyone reads", Users: &UserSelectorSpec{}, Add: []string{"readers"}}}
	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, []UserSpec{{Username: "leaver", State: UserStateAbsent}}))
	assert.False(t, rt.has("leaver", "readers"))
	assert.True(t, rt.has("stayer", "readers"))
}

func TestGlobalRoleAssignmentsGuards(t *testing.T) {
	t.Run("maxUsers", func(t *testing.T) {
		rt := newRoleTenant(t, []string{"readers"},
			fakeTenantUser{name: "a", enabled: true},
			fakeTenantUser{name: "b", enabled: true},
		)
		s := newFakeSyncer(t, rt.f)
		rules := []GlobalRoleAssignmentSpec{{Name: "wide", Users: &UserSelectorSpec{}, Add: []string{"readers"}, MaxUsers: intPtr(1)}}
		require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
		r := resultFor(t, s, SectionGlobalRoleAssignments)
		assert.Equal(t, ActionFailed, r.Action)
		assert.ErrorContains(t, r.Err, "the rule would change 2 users, more than maxUsers 1: nothing was changed")
		assert.Zero(t, rt.writes())
	})

	t.Run("last admin", func(t *testing.T) {
		rt := newRoleTenant(t, []string{"admins"},
			fakeTenantUser{name: "alice", enabled: true, roles: []string{"admins"}},
			fakeTenantUser{name: "bob", enabled: false, roles: []string{"admins"}},
		)
		s := newFakeSyncer(t, rt.f)
		rules := []GlobalRoleAssignmentSpec{{Name: "no admins", Users: &UserSelectorSpec{}, Remove: []string{"admins"}}}
		require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
		r := resultFor(t, s, SectionGlobalRoleAssignments)
		assert.ErrorContains(t, r.Err, `the rule would leave no enabled user with the global role "admins"`)
		assert.Zero(t, rt.writes())
	})

	t.Run("unknown role", func(t *testing.T) {
		rt := newRoleTenant(t, []string{"Operators"}, fakeTenantUser{name: "a", enabled: true})
		s := newFakeSyncer(t, rt.f)
		rules := []GlobalRoleAssignmentSpec{
			{Name: "typo", Users: &UserSelectorSpec{LacksGlobalRole: []string{"Operator"}}, Add: []string{"Operators"}},
			{Name: "fine", Users: &UserSelectorSpec{}, Add: []string{"Operators"}},
		}
		require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
		results := ruleResults(t, s)
		assert.ErrorContains(t, results["typo"].Err, `global role does not exist: "Operator"; did you mean "Operators"?`)
		assert.Equal(t, ActionUpdated, results["fine"].Action, "other rules still run")
	})

	t.Run("sync user lookup fails", func(t *testing.T) {
		rt := newRoleTenant(t, []string{"Operators"}, fakeTenantUser{name: "a", enabled: true, roles: []string{"Operators"}})
		rt.f.JSON("GET /user/currentUser", http.StatusForbidden, map[string]any{"error": "forbidden"})
		s := newFakeSyncer(t, rt.f)
		rules := []GlobalRoleAssignmentSpec{{Name: "retire", Users: &UserSelectorSpec{}, Remove: []string{"Operators"}}}
		require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
		assert.ErrorContains(t, resultFor(t, s, SectionGlobalRoleAssignments).Err, "look up the user running the sync")
		assert.Zero(t, rt.writes())
	})
}

func TestGlobalRoleAssignmentsDryRunIncludesPlannedUsers(t *testing.T) {
	rt := newRoleTenant(t, []string{"admins", "Auditors"},
		fakeTenantUser{name: "alice", email: "alice@example.com", enabled: true, roles: []string{"admins"}},
	)
	// The users section would create new-admin@example.com with admins
	rt.f.JSON("GET /user/t123/users/alice/groups", http.StatusOK, map[string]any{"references": []any{map[string]any{"group": map[string]any{"id": "1", "name": "admins"}}}, "statistics": stats()})
	rt.f.JSON("GET /user/t123/userByName/alice", http.StatusOK, map[string]any{"id": "alice", "userName": "alice", "email": "alice@example.com", "enabled": true})
	client := rt.f.Client()
	s := &Syncer{DryRun: true, DryRunReader: client, Resolver: NewSourceResolver(t.TempDir(), t.TempDir(), false)}

	userSpecs := []UserSpec{
		{Username: "new-admin@example.com", GlobalRoles: AdditiveList([]string{"admins"}...)},
		{Username: "alice"},
	}
	globalRoles := []GlobalRoleSpec{{Name: "Reports"}}
	rules := []GlobalRoleAssignmentSpec{{
		Name:  "admins are auditors",
		Users: &UserSelectorSpec{HasGlobalRole: []string{"admins"}},
		Add:   []string{"Auditors", "Reports"},
	}}
	require.NoError(t, s.SyncUsers(context.Background(), userSpecs))
	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, globalRoles, userSpecs))

	r := resultFor(t, s, SectionGlobalRoleAssignments)
	require.NoError(t, r.Err)
	assert.Equal(t, ActionPlanned, r.Action)
	assert.Equal(t, "2 users matched; add Auditors to 2 (alice, new-admin@example.com); add Reports to 2 (alice, new-admin@example.com)", r.Detail)
	assert.Zero(t, rt.writes(), "a dry run writes nothing")
	assert.Empty(t, rt.f.Requests(http.MethodPost, "/user/t123/users"))
}

func TestGlobalRoleAssignmentsDryRunWithoutReader(t *testing.T) {
	s := &Syncer{DryRun: true}
	rules := []GlobalRoleAssignmentSpec{{Name: "r", Users: &UserSelectorSpec{}, Add: []string{"a"}, Remove: []string{"b"}}}
	require.NoError(t, s.SyncGlobalRoleAssignments(context.Background(), rules, nil, nil))
	r := resultFor(t, s, SectionGlobalRoleAssignments)
	assert.Equal(t, ActionPlanned, r.Action)
	assert.Equal(t, "add a; remove b for the matching users", r.Detail)
}

func TestJoinUserNames(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"}
	assert.Equal(t, "a, b, c, d, e, f, g, h, i, j and 2 more", joinUserNames(names))
	assert.Equal(t, "a, b", joinUserNames(names[:2]))
}

func TestCompileGlob(t *testing.T) {
	testCases := []struct {
		pattern, value string
		match          bool
	}{
		{"*@example.com", "JDOE@Example.com", true},
		{"*@example.com", "jdoe@example.com.evil", false},
		{"ops-?", "ops-1", true},
		{"ops-?", "ops-12", false},
		{"ops-[ab]", "ops-b", true},
		{"ops-[!ab]", "ops-b", false},
		{"a.b", "axb", false},
	}
	for _, tc := range testCases {
		re, err := compileGlob(tc.pattern)
		require.NoError(t, err)
		assert.Equal(t, tc.match, re.MatchString(tc.value), "%s ~ %s", tc.pattern, tc.value)
	}
	_, err := compileGlob("ops-[ab")
	assert.Error(t, err)
}

func TestValidateGlobalRoleAssignments(t *testing.T) {
	testCases := []struct {
		name     string
		content  string
		expected string
	}{
		{"missing name", "globalRoleAssignments:\n  - users: {}\n    add: [a]\n", "globalRoleAssignments[0]: name is required"},
		{"duplicate name", "globalRoleAssignments:\n  - name: r\n    users: {}\n    add: [a]\n  - name: r\n    users: {}\n    add: [a]\n", `globalRoleAssignments[1]: duplicate rule name "r"`},
		{"missing users", "globalRoleAssignments:\n  - name: r\n    add: [a]\n", "globalRoleAssignments[0]: users is required (use users: {} to select every user)"},
		{"no add or remove", "globalRoleAssignments:\n  - name: r\n    users: {}\n", "globalRoleAssignments[0]: add or remove is required"},
		{"add and remove", "globalRoleAssignments:\n  - name: r\n    users: {}\n    add: [a]\n    remove: [a]\n", `globalRoleAssignments[0].add[0]: global role "a" is also in remove`},
		{"add absent role", "globalRoles:\n  - name: a\n    state: absent\nglobalRoleAssignments:\n  - name: r\n    users: {}\n    add: [a]\n", `globalRoleAssignments[0].add[0]: global role "a" has state absent in globalRoles`},
		{"maxUsers", "globalRoleAssignments:\n  - name: r\n    users: {}\n    add: [a]\n    maxUsers: 0\n", "globalRoleAssignments[0]: maxUsers must be at least 1"},
		{"bad glob", "globalRoleAssignments:\n  - name: r\n    users:\n      userName: ['ops-[a']\n    add: [a]\n", "globalRoleAssignments[0].users.userName[0]: invalid pattern"},
		{"empty role", "globalRoleAssignments:\n  - name: r\n    users:\n      hasGlobalRole: ['']\n    add: [a]\n", "globalRoleAssignments[0].users.hasGlobalRole[0]: global role must not be empty"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadManifest(writeManifest(t, tc.content))
			assert.ErrorContains(t, err, tc.expected)
		})
	}

	// An absent role can still be removed or used to select users
	_, err := LoadManifest(writeManifest(t, "globalRoles:\n  - name: old\n    state: absent\nglobalRoleAssignments:\n  - name: r\n    users:\n      hasGlobalRole: [old]\n    add: [new]\n    remove: [old]\n    maxUsers: 5\n"))
	assert.NoError(t, err)
}

func TestSchemaGlobalRoleAssignments(t *testing.T) {
	schema := compileSchema(t)
	assert.NoError(t, validateYAML(t, schema, []byte("globalRoleAssignments:\n  - name: r\n    users:\n      hasGlobalRole: [admins]\n      enabled: true\n    add: [Auditors]\n")))
	assert.Error(t, validateYAML(t, schema, []byte("globalRoleAssignments:\n  - name: r\n    add: [Auditors]\n")), "users is required")
	assert.Error(t, validateYAML(t, schema, []byte("globalRoleAssignments:\n  - name: r\n    users:\n      groups: [a]\n    add: [Auditors]\n")), "unknown selector field")
}

func TestGlobalRoleAssignmentsRunBeforeGlobalRoleDeletes(t *testing.T) {
	assert.Equal(t, SectionGlobalRoleAssignments, deferredDeleteSection(nil))
	assert.Equal(t, SectionUsers, deferredDeleteSection([]string{SectionUsers}))
	i := func(section string) int {
		for idx, s := range SectionOrder {
			if s == section {
				return idx
			}
		}
		return -1
	}
	assert.Equal(t, i(SectionUsers)+1, i(SectionGlobalRoleAssignments))
}
