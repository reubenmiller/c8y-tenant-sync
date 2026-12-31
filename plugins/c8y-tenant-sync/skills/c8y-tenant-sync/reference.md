# tenant-sync reference for agents

Back to [SKILL.md](SKILL.md).

## `validate -o json`

`c8y tenant-sync validate tenant.yaml -o json` prints exactly one JSON object to stdout, also when the manifest is invalid or cannot be read. The exit code is `0` when `valid` is `true` and `1` otherwise. Flag and usage errors (unknown flag, `-o yaml`, too many arguments) print a plain `Error:` line on stderr, exit `1` and print no JSON.

```json
{
  "formatVersion": 1,
  "valid": false,
  "manifests": ["tenant.yaml"],
  "includes": [],
  "errors": [
    {
      "code": "unknown_field",
      "file": "tenant.yaml",
      "line": 2,
      "path": "software[0].sourcee",
      "section": "software",
      "message": "field sourcee not found in type main.SoftwareSpec",
      "hint": "did you mean \"source\"? Valid fields: name, url, description, deviceType, namePrefix, type, typeMap, version, source",
      "schema": "c8y tenant-sync schema --section software -o text"
    }
  ],
  "warnings": []
}
```

| Field | Description |
|-------|-------------|
| `formatVersion` | Shape version of the document (`1`) |
| `valid` | `true` when there are no errors |
| `manifests`, `includes` | The manifests given and the files they included |
| `sections` | Each top-level key which is set, with its item count (`1` for an object). Left out when the manifest could not be loaded |
| `errors`, `warnings` | Problems, see below |
| `sources` | Only with `--check-sources`: one entry per source with `path`, `ok`, and `files`, `detail`, `error` or `skipped`. A failed source is also an `errors` entry with code `source` |

Fields of an error or warning (only `code` and `message` are always set):

| Field | Description |
|-------|-------------|
| `code` | `syntax` (YAML syntax), `unknown_field`, `type` (wrong YAML type or value), `invalid` (a validation rule), `source` (`--check-sources`), `load` (file not found, download failed, sops, include cycle, anything else), `warning` |
| `file` | The file of the problem, as a display name (relative to the first manifest, `-` for stdin, a URL, or `bundle!path`). Empty for problems found after the manifests were merged |
| `line` | Line in `file`, when the YAML decoder reports it. Inside `alarmMapping`, managed lists, `applications[].extensions` and `include` it is the line of the enclosing entry |
| `path` | Path in the manifest, such as `software[1].source` or `microservices "my-ms"`. Not a strict JSON path. Empty for `syntax` |
| `section` | The top-level section of `path` |
| `message` | The problem, without the path |
| `hint` | A suggestion, for unknown fields: the closest field name and the valid fields |
| `schema` | The command which documents the section |

Known limits:

- Decode errors and rule errors are found in separate passes. After you fix the decode errors, rule errors can appear.
- The load stops at the first file which fails. With includes, validate again after each fix.
- A fatal decode error (a bad `include` entry, an invalid alarm severity or quantity) can hide other decode errors.
- Problems found after the merge index the merged lists. With an include or several manifests, their `file` is empty and the index in `path` counts entries of the merged list.
- A `${VAR}` value which contains newlines shifts the line numbers after it.

## Run report

`--report -` writes the JSON report to stdout (Markdown with `--report-format markdown`). Everything for humans (banner, progress, summary) then goes to stderr. It can be combined with file reports; only one `-` is allowed. With `-`, a run which stops before it syncs (invalid manifest, missing session, run not confirmed) still writes a short report with `error` set, `summary.status` `failed` and empty `results`. A file report is not written in that case.

```json
{
  "formatVersion": 1,
  "toolVersion": "1.2.3",
  "manifest": "tenant.yaml",
  "host": "https://example.cumulocity.com",
  "dryRun": true,
  "summary": {"status": "success", "total": 2, "changes": 2, "counts": {"planned": 2}},
  "results": [
    {"section": "tenantOptions", "item": "configuration/my.setting", "action": "planned", "detail": "set value"},
    {"section": "alarmMapping", "item": "c8y_LegacyAlarm", "action": "planned", "detail": "delete if it exists", "delete": true}
  ]
}
```

| Field | Description |
|-------|-------------|
| `formatVersion` | Shape version of the report (`1`) |
| `toolVersion`, `manifest` | Version of tenant-sync and the manifest as given |
| `host` | Cumulocity host of the session; left out in a dry run without a session |
| `dryRun` | `true` for a dry run. Check it after an apply: `C8Y_SETTINGS_DEFAULTS_DRY` can turn an apply into a dry run |
| `error` | Why the run stopped or was aborted. With `run --on-error continue`: the errors of all target tenants which stopped, one per line, each naming its tenant |
| `summary.status` | `success`, or `failed` when an item failed or the run was aborted |
| `summary.total`, `summary.changes`, `summary.counts` | Number of items, of created, updated, deleted and planned items, and of items per action |
| `results[].tenant` | Target tenant; empty for the session tenant. In a dry run with targets it is the selection label, such as `all child tenants` |
| `results[].section`, `item`, `action`, `detail`, `error` | The item. `action` is one of `created`, `updated`, `deleted`, `unchanged`, `skipped`, `executed`, `planned`, `failed` |
| `results[].delete` | `true` when the result deletes or removes something, or would in a dry run |
| `sections[]`, `targets[]` | Timings per section and per target tenant |

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | Success. With `--fail-on-change`: no item was created, updated, deleted or planned |
| `1` | Error: invalid manifest, failed item, aborted run, report not written, run not confirmed, bad flags |
| `2` | Only with `run --fail-on-change`: the run finished without errors and at least one item was created, updated, deleted or planned (in a dry run: would be written or checked) |

Through go-c8y-cli, `2` is not unique: go-c8y-cli uses `2` when a command is cancelled, and a crash also exits `2`. go-c8y-cli's own failures before the extension starts use codes from 100 (for example 101 user error, 102 no session). So:

- Any code other than `0` and `2` is an error.
- Treat `2` as "changes" only when stdout parses as a report with `summary.status` `success` and `summary.changes` greater than 0. Otherwise treat it as an error and read stderr.

## What a dry run compares

A dry run records every write as `planned`.

| Sections | In a dry run |
|----------|--------------|
| `alarmMapping`, `smartGroups`, `dashboards` (experimental), `loginOptions`, `inventoryRoles`, `users`, `globalRoleAssignments`, `deploymentManager` | Read the tenant and compare: report `unchanged` or `planned` |
| All others, including `software`, `firmware`, `configuration`, `microservices`, `extensions`, `applications`, `tenantOptions`, `deviceGroups` | List the work they would do or check as `planned` without comparing it with the tenant, on every dry run, also right after a successful apply. For a microservice with `subscribed: auto`, only the tenant of the session is read |

An apply compares more than a dry run. For `configuration`, it compares the uploaded file with inline `content` or the `source` file, and overwrites a file which differs, including one changed by hand in the tenant. A dry run does not show this, so tell the user before the apply. `replace: true` is not needed for changed content.

So `run --dry --fail-on-change` exits `2` for almost any manifest with list-only sections. `2` from a dry run means "the run would write or check at least one item", not "the tenant differs". Verify an apply with its own report, not with a second dry run.

A dry run does not resolve target tenants either: results carry labels such as `all child tenants` or `tenants matching domain=...`. List the real tenants with a read-only command before asking for approval.
