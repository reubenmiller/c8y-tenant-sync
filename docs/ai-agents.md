# Using tenant-sync with AI agents

AI coding agents, such as Claude Code, can configure and apply tenant-sync manifests for you: add a software package from a GitHub release, roll a new firmware out, or check a Cumulocity tenant for drift. This guide covers the agent skill which teaches them how, and the machine-readable output they rely on. The same output is useful for scripts and CI pipelines.

## The agent skill

The skill teaches an agent one loop and a set of safety rules:

1. Start from an existing manifest, `export` the current tenant, or `init` a skeleton.
2. Learn the section to change with `schema --section <name> -o text`, instead of reading the whole README or JSON schema.
3. Edit the manifest.
4. Validate with `validate -o json` and fix every error.
5. Dry run with `run --dry --report -`.
6. Show you the changes, and every delete, and ask for your approval.
7. Apply, and check the report of the apply.

The safety rules: always validate and dry run first; never put secrets in a manifest (use `valueFrom`, `passwordFrom`, `tokenFrom`, `${NAME}` references or sops) and never ask you to paste one into the chat; ask before `--replace`, any target tenant selection (`--all-children`, `--target`, `--target-selector`, the `targets` and `tenants` sections), `hooks`, `commands` and `--allow-remote-commands`; never pick a go-c8y-cli session on its own.

The skill is in [plugins/c8y-tenant-sync/skills/c8y-tenant-sync](../plugins/c8y-tenant-sync/skills/c8y-tenant-sync/SKILL.md), with a [reference](../plugins/c8y-tenant-sync/skills/c8y-tenant-sync/reference.md) of the output fields and exit codes, and [patterns](../plugins/c8y-tenant-sync/skills/c8y-tenant-sync/patterns.md) for common external assets.

### Installing the skill

Install it in one of two ways, not both (two copies would give the agent two skills with the same purpose).

As a Claude Code plugin from this repository:

```text
/plugin marketplace add reubenmiller/c8y-tenant-sync
/plugin install c8y-tenant-sync@c8y-tenant-sync
```

The plugin has no version number, so Claude Code updates it to the latest commit of the default branch. It can then describe flags which your installed extension does not have yet; keep the extension up to date with `c8y extensions update tenant-sync`.

Or from the binary, which embeds the skill of its own version:

```sh
# For the current project
c8y tenant-sync skill --output-dir .claude/skills

# For every project
c8y tenant-sync skill --output-dir ~/.claude/skills

# Update it after updating the extension
c8y tenant-sync skill --output-dir ~/.claude/skills --force
```

`skill --output-dir DIR` writes the files to `DIR/c8y-tenant-sync/` and prints that folder. It does not overwrite existing files without `--force`. `c8y tenant-sync skill` without flags prints `SKILL.md`, for agents which take instructions from a file or prompt.

## Machine-readable output

| Command | Output |
|---------|--------|
| `c8y tenant-sync validate tenant.yaml -o json` | One JSON document on stdout, also when the manifest is invalid or missing: `valid`, the manifests and includes, the item count of each section, and `errors` and `warnings` with `code`, `file`, `line`, `path`, `section`, `message`, `hint` and the `schema` command of the section |
| `c8y tenant-sync run tenant.yaml --dry --report -` | The JSON run report on stdout (Markdown with `--report-format markdown`); the banner, progress and summary go to stderr. Also written when the run stops before it syncs, with `error` set |
| `c8y tenant-sync schema --list-sections` | The top-level sections with type and description (`-o json` for JSON) |
| `c8y tenant-sync schema --section software -o text` | A compact summary of one section: fields, types, rules and an example. Without `-o text`, a self-contained JSON schema of the section |

Both JSON documents carry `formatVersion` (`1`). It changes only for a breaking change; new fields can be added at any time. Report results which delete or remove something, or would in a dry run, have `delete: true`.

The fields are described in the [skill reference](../plugins/c8y-tenant-sync/skills/c8y-tenant-sync/reference.md) and in [Run reports](../README.md#run-reports).

### Known limits of `validate -o json`

- Decode errors (YAML syntax, unknown fields, wrong types) and rule errors are found in separate passes. Fix the decode errors first; rule errors can appear afterwards.
- The load stops at the first file which fails, so with includes, validate again after each fix.
- A fatal decode error, such as a bad `include` entry or an invalid alarm severity, can hide other decode errors.
- Inside `alarmMapping`, managed lists, `applications[].extensions` and `include`, `line` is the line of the enclosing entry, and `path` names the bad key.
- Problems found after the manifests are merged have no `file` when there are several manifests or includes, and their index counts the merged list.
- A `${VAR}` value which contains newlines shifts the line numbers after it.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | Success. With `--fail-on-change`: no item was created, updated, deleted or planned |
| `1` | Error: invalid manifest, failed item, aborted run, report not written, run not confirmed, bad flags |
| `2` | `run --fail-on-change` only: the run finished without errors and at least one item was created, updated, deleted or planned (in a dry run: would be written or checked) |

Through go-c8y-cli, `2` also means a cancelled command, and a crash exits `2` too. go-c8y-cli's own failures before the extension starts use codes from 100. So any code other than `0` and `2` is an error, and `2` means "changes" only when stdout parses as a report with `summary.status` `success` and `summary.changes` greater than 0:

```sh
c8y tenant-sync run tenant.yaml --dry --fail-on-change --report - --noProgress > report.json
code=$?
if [ "$code" -eq 2 ] && jq -e '.summary.status == "success" and .summary.changes > 0' report.json > /dev/null; then
  echo "changes detected"
elif [ "$code" -ne 0 ]; then
  echo "error" >&2
fi
```

A run over several target tenants starts no further tenants after one stops with an error. With `--on-error continue` it attempts all of them, exits `1`, and `error` in the report names every tenant which stopped.

Up to v0.15.0, `--fail-on-change` exited `1` when it detected changes. Pipelines which test for a non-zero code work as before.

## What a dry run compares

A dry run records every write as `planned`. Only `alarmMapping`, `smartGroups`, `dashboards`, `loginOptions`, `inventoryRoles`, `users`, `globalRoleAssignments` and `deploymentManager` read the tenant in a dry run and report `unchanged` when nothing differs. The other sections, including `software`, `firmware`, `microservices`, `applications` and `tenantOptions`, list the work they would do or check as `planned` on every dry run, also right after a successful apply.

So a dry run with `--fail-on-change` exits `2` for almost any manifest, and `2` means "the run would write or check at least one item", not "the tenant differs". The dry run also does not resolve target tenants: the results show the selection, such as `all child tenants`. The skill tells the agent to verify an apply through its own report, and to list the target tenants with a read-only command before it asks for approval.

## An example session

You ask: "Add the latest thin-edge.io packages for arm64 to the software repository of the staging tenant."

The agent:

1. Checks the extension and the go-c8y-cli session, and tells you which tenant the session points at.
2. Reads `c8y tenant-sync schema --section software -o text`, and adds a GitHub source to `tenant.yaml`.
3. Runs `c8y tenant-sync validate tenant.yaml -o json` until `valid` is `true`.
4. Runs `c8y tenant-sync run tenant.yaml --only software --dry --fail-on-change --report - --noProgress > dry.json`, and shows you the planned software versions.
5. After your yes, runs `c8y tenant-sync run tenant.yaml --only software --force --report run.json --noProgress`, checks that `dryRun` is `false`, `host` is the staging tenant and no item failed, and reports the created versions.
