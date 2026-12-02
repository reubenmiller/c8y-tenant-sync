# Proposal: assign global roles to users chosen by a rule

Status: implemented

## Summary

Today a global role reaches a user in one way only: the user has an entry in `users` and lists the role in `users[].globalRoles`. That works for a handful of named users, but not for jobs like these:

- "Every user who has `admins` also gets `Auditors`."
- "Everyone with an `@example.com` address gets `readers`."
- "Nobody keeps the retired `Legacy operators` role."
- "Only users who have `Plant managers` may have `Tenant Manager`."

The users in question are a mix of users who already exist in the tenant (created by hand, by SSO, or by an earlier run) and users which the same manifest creates. Listing them all by name means exporting users, keeping the list up to date, and adding a `users` entry for people the manifest otherwise has no reason to manage.

This proposal adds a new section, `globalRoleAssignments`. Each entry is a rule: a **selector** that picks users, and the global roles to **add** to or **remove** from them.

```yaml
globalRoleAssignments:
  - name: admins are auditors
    users:
      hasGlobalRole: [admins]
    add: [Auditors]

  - name: retire legacy operators
    users: {}                       # every user
    remove: [Legacy operators]
```

## Goals and non-goals

Goals:

- Add or remove global roles on every user who matches a selector, without naming the users.
- See users which exist in the tenant and users which the same run creates, the same way.
- Show exactly which users change in a dry run, before anything is written.
- Make it hard to lock people (or the sync itself) out of the tenant by mistake.

Non-goals (for now):

- Inventory roles. The same selector could drive `inventoryRoles` later (see [Later](#later)), but global roles come first.
- Creating users. A rule only changes users who exist (or which the `users` section creates in the same run).
- Replacing SSO access mapping. SSO rules decide roles at login from token claims; these rules decide roles from what is in the tenant.

## Proposed design

### 1. A new section: `globalRoleAssignments`

```yaml
globalRoleAssignments:
  - name: <label>          # required, unique; used in reports and --dry output
    users: <selector>      # required; {} selects every user
    add: [<role>, ...]     # global roles to give the selected users
    remove: [<role>, ...]  # global roles to take from the selected users
    maxUsers: <n>          # optional guard, see "Safety"
```

At least one of `add` or `remove` is required, and a role may not be in both lists of the same rule.

Why a separate section, and not a field on `globalRoles[]` or on `users[]`:

- A rule often concerns roles the manifest does not define, such as the built-in `admins` or `readers`. Hanging the rule on a `globalRoles` entry would force an entry (and its additive permission sync) just to carry the rule.
- One rule can add and remove several roles at once ("move everyone from `Legacy operators` to `Operators`").
- It keeps `users[]` meaning "this named user", and keeps rules in one place that a reviewer can read on its own.

### 2. The selector

All criteria in a selector must match (AND). Inside a list, any value may match (OR). An empty selector `{}` matches every user (except the exclusions in [Who is never matched](#who-is-never-matched)).

| Criterion | Matches a user who | Example |
| --- | --- | --- |
| `hasGlobalRole` | has **any** of the listed global roles | `[admins, Tenant Manager]` |
| `hasAllGlobalRoles` | has **all** of the listed global roles | `[readers, Operators]` |
| `lacksGlobalRole` | has **none** of the listed global roles | `[business]` |
| `userName` | has a userName matching any glob | `["*@example.com", "ops-*"]` |
| `email` | has an email matching any glob | `["*@example.com"]` |
| `enabled` | has this account state | `true` |
| `declared` | is (`true`) or is not (`false`) declared in the `users` section of this manifest | `true` |
| `exclude` | (negative) does **not** have a userName matching any glob | `["svc-*", "break-glass@example.com"]` |

Notes:

- Globs use `*`, `?` and `[...]`, matched case-insensitively against the whole value, like other patterns in the manifest (see `tag_pattern.go`). No regular expressions in the first version; globs cover the realistic cases and are easier to review.
- `declared: true` limits a rule to the users the manifest manages by name (for example "every user in this manifest also gets `readers`"), without repeating the role in each entry. `declared: false` limits it to users the manifest does not name.
- Role names in `hasGlobalRole`, `hasAllGlobalRoles`, `lacksGlobalRole`, `add` and `remove` must exist in the tenant or be declared `present` in `globalRoles`. An unknown name fails the rule with a "did you mean" hint (`names.go`), instead of quietly matching nobody.
- Globs also accept `[!...]` for a negated class.
- Possible extensions, not in the first version: `customProperties` (match a field of `customProperties`), `lastLoginBefore` for dormant accounts, and `hasInventoryRole`.

#### Who is never matched

- **Device users** (userName `device_*`, created by device bootstrap) and microservice service users. The users API leaves device users out by default, and service users are only members of roles, not listed users, so neither is ever selected. An explicit `includeDeviceUsers: true` on the selector could be added later if a use case appears.
- **Users with `state: absent`** in the `users` section. They are deleted after this section anyway, so changing their roles first is noise.
- **The user running the sync**, for `remove` only. The sync must not take its own permissions away mid-run. This matches the existing rule that a global role of the user running the sync is never deleted. `add` still applies to it.

### 3. When rules run and what they see

Order in `SectionOrder`: after `users`, before `loginOptions`:

```text
globalRoles → inventoryRoles → users → globalRoleAssignments → loginOptions → …
```

So:

- Roles created in `globalRoles` can be added.
- Users created by `users` are already in the tenant, with the roles their entry gave them, and are matched like any other user. This is the "mix of existing and manifest-created users" case.
- Global roles with `state: absent` are deleted after `users` today. They now come after this section, so a rule may not `add` a role that is absent (validation error), but may still select users by it or remove it.

Evaluation uses an in-memory model of the tenant:

1. List all users once (`GET /user/{tenant}/users`, paged), and the members of each global role the rules refer to (`GET /user/{tenant}/groups/{id}/users`). A fixed number of requests per run, not one per user.
2. Apply the rules **in the order they are written**, to the in-memory model. A later rule sees the result of earlier ones: if rule 1 adds `Auditors` to every admin, rule 2 with `hasGlobalRole: [Auditors]` also sees those admins.
3. Compare the model with the listing and write only the difference: one assignment or unassignment per (user, role) pair that actually changes.

Rules are a single pass, never repeated to a fixed point, so they cannot loop. Because the order is the order in the file, the result is the same on every run, and a second run reports `unchanged`.

### 4. Conflicts with `users[].globalRoles`

`users[].globalRoles` is additive, so it never conflicts with `add`. It does conflict with `remove`: if `users[3]` lists `Operators` and a rule removes `Operators` from that user, the `users` section adds it back on every run and the rule takes it away again.

The named entry wins: a rule never removes a role that the user's own `users` entry lists. The pair is reported once as `skipped: listed in users[3].globalRoles`, so the reviewer sees the conflict without the tenant flapping.

### 5. Reporting and dry run

One report line per rule, plus the users it changed:

```text
  ↻ [globalRoleAssignments] admins are auditors (updated): 3 users matched; added Auditors to 2 (jdoe@example.com, ops-lead@example.com)
  ✓ [globalRoleAssignments] retire legacy operators (unchanged): 41 users matched
  ↻ [globalRoleAssignments] move to new operators (updated): 5 users matched; added Operators to 5 (...); removed Legacy operators from 5 (...)
```

A dry run (`--dry`) does the same evaluation and prints the same lines as `planned`, with `add` and `remove` in place of `added` and `removed`. It has to account for users the `users` section *would* create in this run, which do not exist yet in a dry run. The `users` section already builds a plan per user (`plan.globalRoles`); the dry run adds those planned users and their planned roles to the in-memory model before the rules run. Without that, a dry run would under-report what a real run does for new users.

Long user lists are cut to the first 10 names plus "and N more".

### 6. Safety

Bulk role changes are the most likely way for a manifest to lock people out, so the defaults are conservative:

- **Sync user protection:** never removes roles from the user running the sync (see above).
- **Last admin protection:** a rule that would leave no enabled user with `admins` fails without writing anything.
- **A failing rule changes nothing**, and the rules after it still run.
- **`maxUsers` guard:** when set, a rule that would change more users than `maxUsers` fails without writing anything. It catches a selector that is wider than intended (for example a typo turning `userName: "ops-*"` into `"*"`). Recommended for every rule with `remove`.
- **Unknown names fail:** role names that do not exist fail the rule, so a typo cannot turn a selector into "match nobody" (or, with `lacksGlobalRole`, "match everybody").
- **No implicit removal:** a role is removed only when it is in a rule's `remove`. There is no mode that removes roles a rule does not mention.

### 7. Permissions of the sync user

Listing users needs `ROLE_USER_MANAGEMENT_READ`, and assigning or removing global roles needs `ROLE_USER_MANAGEMENT_ADMIN`. The `users` section already needs both, so the service user credentials (`sync_credentials_scope.go`) only need a new entry mapping `globalRoleAssignments` to the same roles, so that `--only globalRoleAssignments` requests them.

### 8. SSO users

Users created by SSO are ordinary users once they exist, so rules match them. If the SSO login option re-applies its access mapping on every login, Cumulocity may reset their global roles at the next login and the next sync puts them back. The docs should say so, and point to the SSO access mapping for roles that depend on token claims.

## Examples

Every admin is also an auditor:

```yaml
globalRoleAssignments:
  - name: admins are auditors
    users:
      hasGlobalRole: [admins]
    add: [Auditors]
```

Company staff can read, contractors and service accounts excluded:

```yaml
globalRoleAssignments:
  - name: staff can read
    users:
      email: ["*@example.com"]
      enabled: true
      exclude: ["svc-*"]
    add: [readers]
```

Retire a role, moving its holders to the replacement:

```yaml
globalRoles:
  - name: Operators
    permissions: [ROLE_ALARM_ADMIN, ROLE_INVENTORY_READ]

globalRoleAssignments:
  - name: move to new operators
    users:
      hasGlobalRole: [Legacy operators]
    add: [Operators]
    remove: [Legacy operators]
    maxUsers: 50
```

After a run, `Legacy operators` has no members and can be given `state: absent` in `globalRoles`.

`Tenant Manager` only for plant managers:

```yaml
globalRoleAssignments:
  - name: tenant manager only for plant managers
    users:
      hasGlobalRole: [Tenant Manager]
      lacksGlobalRole: [Plant managers]
    remove: [Tenant Manager]
    maxUsers: 5
```

Every user named in the manifest gets a baseline role:

```yaml
globalRoleAssignments:
  - name: managed users baseline
    users:
      declared: true
    add: [readers]
```

## Alternatives considered

- **A `members` selector on `globalRoles[]`.** Reads well for a single role ("these users have this role"), but cannot move users from one role to another in one rule, and forces a `globalRoles` entry for built-in roles. It could be added later as shorthand that expands to a rule.
- **An `exact` mode ("this role is held by exactly the matching users").** Powerful, but a wrong selector silently strips the role from everyone else. The same effect is available by writing the removal side as its own rule with `lacksGlobalRole` or `exclude` and a `maxUsers` guard, which keeps each removal visible in the manifest. Worth revisiting once rules have been in use.
- **Templates or anchors in `users`.** YAML anchors already let entries share a role list, but still need every user named.
- **Evaluate every rule against the tenant as it was before the section ran.** Order-independent, but then chained rules (rule 2 depends on what rule 1 added) take two runs to settle, and a dry run of the first run does not show the final state.

## Later

- The same selector for inventory roles: `inventoryRoleAssignments` with `group` and `roles`, for "every operator gets `Site operator` on `Plant Berlin`".
- Export: `export --only globalRoleAssignments` cannot infer rules, but could print a summary of role membership to help write them.
- `customProperties` and `lastLoginBefore` criteria.

## Implementation outline

- `manifest.go`: `GlobalRoleAssignmentSpec` and `UserSelectorSpec`, validation (unique names, `add`/`remove` not both empty and not overlapping, absent roles, known roles where the manifest declares them), JSON schema (`tenant.schema.json` via `cmd_schema.go`).
- `sync.go`: `SectionGlobalRoleAssignments` in `SectionOrder` after `SectionUsers`, `--only` support, README section list.
- `sync_global_role_assignments.go`: list users once, build the model (plus planned users in a dry run), apply rules in order, apply the guards, write the diff with the existing `UserGroups.Users.AssignUser` and an unassign call, record per rule.
- `sync_users.go`: expose the planned users and roles to the new section for dry runs.
- `sync_credentials_scope.go`: roles needed by the new section.
- Tests against `fakec8y_test.go`: matching of each criterion, rule order and chaining, conflict with `users[].globalRoles`, device users and the sync user never matched for `remove`, `maxUsers` and last-admin guards, dry run including users created in the same run, second run unchanged.
- README: a "Assigning global roles by rule" subsection next to "Global roles and users".
