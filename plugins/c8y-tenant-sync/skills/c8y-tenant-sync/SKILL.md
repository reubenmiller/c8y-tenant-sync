---
name: c8y-tenant-sync
description: Configure and apply c8y tenant-sync manifests (tenant.yaml) to keep Cumulocity tenants up to date with external assets such as software and firmware from GitHub releases or URLs, microservices, UI extensions, tenant options, users and roles. Use when creating, editing, validating, previewing or applying a tenant-sync manifest with "c8y tenant-sync", running a drift check, setting up GitOps for a Cumulocity tenant, or rolling a manifest out to child tenants.
---

# Cumulocity tenant-sync

tenant-sync is a go-c8y-cli extension (`c8y tenant-sync`). It applies a declarative YAML manifest idempotently to one or more Cumulocity tenants, using the active go-c8y-cli session. The same manifest can be applied again and again; items which already match are left alone.

## Before you start

- Check the extension: `c8y tenant-sync --version`, and that `c8y tenant-sync schema --list-sections` works. If it does not, ask the user to update it with `c8y extensions update tenant-sync`.
- Check the session with `c8y sessions get` (or the session tool of the c8y MCP server) and tell the user which tenant it points at. Agent shells usually do not inherit `set-session`. If there is no session, ask the user which one to use, then call `c8y --session <name> tenant-sync ...` (a global flag, placed before `tenant-sync`) or have the user export `C8Y_SESSION`. Never pick a session yourself. A dry run of list-only sections does not contact the tenant, so it does not prove the session works; `c8y currenttenant get` does.
- `init`, `validate`, `schema` and `skill` do not contact Cumulocity (`validate` may download URL manifests, remote includes and bundles, and `--check-sources` calls GitHub). `export` and `run` talk to the tenant.
- Give tenant-sync flags such as `-o`, `--force` and `--noProgress` after `tenant-sync`, not before it.
- Learn things in this order: `c8y tenant-sync <command> --help` and `--examples`, then `c8y tenant-sync schema --list-sections` and `c8y tenant-sync schema --section <name> -o text`. For prose, read only the matching `###` section of the README (in the folder shown by `c8y extensions list`, or on [GitHub](https://github.com/reubenmiller/c8y-tenant-sync/blob/main/README.md)). Never read the whole README or `tenant.schema.json`: they are very large.

## Safety rules

These are hard rules.

1. Always validate, then dry run, before any apply. Show the user the dry run summary and get an explicit yes before running without `--dry`.
2. Never put secrets in a manifest. Use `valueFrom: {env: NAME}` or `valueFrom: {generate: NAME}` for tenant options, `passwordFrom` for user passwords and `adminPasswordFrom` for child tenant admins, `tokenFrom: {env: NAME}` for GitHub tokens, `${NAME}` environment references, or a sops-encrypted manifest. Never ask the user to paste a secret into the chat: ask them to export the variable in the shell or session you use, or to use sops. Never print secret values or a `*.secrets.yaml` file.
3. These need the user's explicit approval for this run: `--replace`, `--all-children`, `--target`, `--target-selector`, `--ignore-targets`, adding or changing a `targets` or `tenants` section, adding or changing `hooks` or `commands` (they run `sh -c` locally on apply), and `--allow-remote-commands`.
4. Target tenants: a dry run shows the selection, not the tenants (it makes no API calls for targets). Before you ask for approval, state the selection (flags and `targets.*`) and, where possible, list the real tenants with a read-only command such as `c8y tenants list` or the read tool of the c8y MCP server. An empty `tenant` in a report result is the session tenant (`host`).
5. A run from your shell usually has no terminal, so tenant-sync does not prompt. You are the confirmation. After the user's yes, add `--force` to the apply so it never blocks on a prompt. If it fails with `--confirm needs a terminal`, the user has set `C8Y_SETTINGS_DEFAULTS_CONFIRM`; ask them to run the apply themselves.
6. Deletions: before the dry run, scan your manifest change for `state: absent` and `mode: exact`. In the dry run report, call out to the user, item by item, every result with `delete: true`.
7. Do not edit `manifest.enc.yaml` or other sops-encrypted files directly. Use `sops edit` only if the user asks.

## The loop

1. **Start** from an existing manifest, or describe the current tenant with `c8y tenant-sync export --only tenantOptions,microservices --output-file tenant.yaml`, or create a skeleton with `c8y tenant-sync init` (it also creates a `packages` folder and adds `*.secrets.yaml` to `.gitignore`). Never apply `init --full`: it is the annotated example, with active users, roles and more.
2. **Learn the section** you need: `c8y tenant-sync schema --section software -o text`, and `c8y tenant-sync schema --section software.source -o text` for one field. The text shows the fields, types, rules (`exactly one of ...`) and an example.
3. **Edit** the manifest. Keep the `# yaml-language-server: $schema=...` first line. See [patterns.md](patterns.md) for common asset patterns.
4. **Validate**: `c8y tenant-sync validate tenant.yaml -o json`. Fix every entry of `errors` (use `path`, `line`, `hint` and the `schema` command of the entry) and repeat until `valid` is `true`. Rule errors can appear only after decode errors are fixed, and the load stops at the first failing file, so a second round of errors is not caused by your fix. Add `--check-sources` to check that GitHub releases, URLs and local paths resolve. Exit `1` with empty stdout means the command line itself was wrong.
5. **Dry run**, scoped to the sections you edited:

   ```sh
   c8y tenant-sync run tenant.yaml --only software,firmware --dry --fail-on-change --report - --noProgress > dry.json
   ```

   Exit `0`: nothing to write or check. Exit `2`: the run would write or check at least one item; confirm it with `summary` (see the exit code rule in [reference.md](reference.md)). Any other code: an error; read `error` in the report and stderr.
6. **Show the user** the changes. Query the report instead of printing it whole:

   ```sh
   jq '{summary, changes: [.results[] | select(.action != "unchanged")]}' dry.json
   ```

   Without jq, read `summary` first. Group by tenant and section, flag every `delete: true`, and explain that `planned` means "would be applied or checked". Most sections do not read the tenant in a dry run, so they always show `planned` (table in [reference.md](reference.md)).
7. **Apply** after the user's yes, with a report file:

   ```sh
   c8y tenant-sync run tenant.yaml --only software,firmware --force --report run.json --noProgress
   ```

   A long apply can outlast your command timeout; run it in the background if you can, then read the file. Check that `dryRun` is `false` (`C8Y_SETTINGS_DEFAULTS_DRY` can turn an apply into a dry run) and that `host` is the tenant the user confirmed.
8. **Verify** with the apply report: `summary.status` is `success` and no result is `failed`. Report `created`, `updated`, `deleted` and `unchanged` per item. Only the comparing sections can be expected to show `unchanged` in a later dry run; for list-only sections use a read-only check (for example `c8y software versions list`) if the user wants proof.

## More

- [reference.md](reference.md): the fields of `validate -o json` and of the run report (`formatVersion`, `delete`), exit codes, and what a dry run compares.
- [patterns.md](patterns.md): GitHub releases, URLs, named sources, Cloudsmith, targets, includes and a scheduled drift check.

## Common errors and fixes

| Problem | Fix |
|---------|-----|
| `unknown_field` | Use the field named in `hint`; check the field list with the `schema` command of the entry |
| `exactly one of` or `mutually exclusive` | Read the `Rules:` line of `schema --section <name> -o text` and keep only one variant |
| A source is not found | `validate --check-sources -o json`; check the path, repository, tag and asset patterns |
| GitHub rate limit | Ask the user to export `GITHUB_TOKEN` or `GH_TOKEN` in your shell |
| No session or the wrong tenant | Ask the user which session to use (see [Before you start](#before-you-start)) |
| Some items `failed` | Read `error` of those results; with the user's approval, run the apply again with `--retry-failed 2` |
| One target tenant stopped the run | Read `error` of the report and fix the cause. To apply the other tenants anyway, with the user's approval, add `--on-error continue`: every tenant is attempted and `error` lists all which stopped |
