# c8y-tenant-sync

A GitOps-style CLI tool for keeping Cumulocity IoT tenants in sync with a declarative manifest. Describe the desired tenant state in a YAML file (software, firmware and configuration repositories, tenant options, feature toggles, retention rules, application subscriptions, users, global roles and inventory roles, SmartREST 2.0 templates, device profiles) and apply it idempotently to one or more tenants.

It is a [go-c8y-cli](https://goc8ycli.netlify.app/) binary extension, so it runs as `c8y tenant-sync` and uses your active c8y session. It started as the [tenant-sync example](https://github.com/reubenmiller/go-c8y/tree/v2/examples/tenant-sync) of the go-c8y SDK, which generalises the software-uploader example: the same filename parsing and idempotent upload logic, extended to firmware and configuration, with artifact sources that can be local files **or GitHub releases**, all driven from a single configuration file.

## Concept

```
                     ┌──────────────────┐
  manifest.yaml ───▶ │   tenant-sync    │ ───▶ Tenant A (C8Y_* env)
                     │                  │
  sources:           │  resolve sources │      • software repository
   • local files     │  parse artifacts │      • firmware repository
   • GitHub releases │  diff + apply    │      • configuration repository
   • external URLs   │  (idempotent)    │      • device profiles
                     └──────────────────┘      • tenant options
                                               • feature toggles
                                               • application subscriptions
                                               • users & global roles
                                               • SmartREST 2.0 templates
                                               • retention rules
```

Because every operation is idempotent (get-or-create / upsert), the same manifest can be applied repeatedly and to multiple tenants. Keep it in git, run it from CI, and your tenants stay in sync with the source of truth.

## Features

- 📄 **Declarative manifest**: one YAML file describes the desired tenant state
- 🔁 **Idempotent**: safe to run repeatedly; unchanged items are left alone
- 📦 **Software repository sync**: smart filename parsing for .deb, .rpm, .apk, .ipk, archives, etc. (same parser as the go-c8y software-uploader example), grouped by name + architecture + type
- 🧱 **Firmware repository sync**: understands OS image naming from common build systems
  - **Yocto/OpenEmbedded**: `core-image-minimal-raspberrypi4-64-20240115103000.rootfs.wic.bz2`
  - **Buildroot**: `*.img`, `*.img.gz`, `sdcard.img`, `*.ext4`, `*.squashfs`
  - **Rugix Bakery**: `*.img.xz`, `*.rugixb`
  - **Update frameworks**: `*.swu` (SWUpdate), `*.raucb` (RAUC), `*.mender`
  - **Custom types**: any extension, with a `versionPattern` regex for custom naming schemes
- ⚙️ **Configuration repository sync**: upload configuration files with type and device type filters
- 🐙 **GitHub sources**: point any entry at a GitHub repository: assets are pulled from releases (`latest`, a specific tag, or `all`), with the release tag as the version fallback; `linkOnly` mode references download URLs without re-hosting binaries (the default for firmware)
- 🌐 **HTTP sources**: download files from any http(s) server, such as Artifactory, Nexus or a staging server, with basic authentication from a named source which is declared once and shared by every entry; credentials never follow a redirect to another host
- 📦 **Cloudsmith sources**: pull packages from Cloudsmith repositories, such as the public thin-edge.io repositories (`thinedge/tedge-release`, `thinedge/tedge-main`, `thinedge/community`), with the name, version, architecture and software type taken from the package metadata; versions are installed by the device's package manager, or link or upload the package
- 🚀 **Deployment Manager** (private preview): declare deployments (rollout profiles) with their gate configuration, safety conditions and versions, publish drafts and roll back to an earlier version
- 🧩 **Device profiles**: declare firmware/software/configuration bundles; binary URLs are resolved from the tenant automatically
- 🎛️ **Tenant options & feature toggles**: set options, enable/disable features, subscribe/unsubscribe microservices and web applications, upload UI extensions and install them into web applications
- 🚨 **Alarm mapping**: give the alarms of a type a new severity and text (or drop them), with `type`, `severity` and `description` fields instead of raw tenant options
- 🗑️ **Retention rules**: ensure retention rules exist, matched by their selector (dataType/fragmentType/type/source) with the retention period updated when it differs
- 📜 **Trusted certificates**: upload device CA certificates (PEM/DER) into the trust store (matched by fingerprint, with name/status/auto-registration updated when they differ), plus certificate revocation lists from CSV files, and enabling or disabling the tenant's Cumulocity CA
- 🗂️ **Device groups**: create the same tree of device groups (regions, sites, production lines, customers) in every tenant, with descriptions and custom fragments
- 🔍 **Smart groups**: create smart groups whose devices are selected by an inventory query, with their device list table, visibility and custom fragments
- 📊 **Dashboards** (experimental): create device type dashboards from the file the UI exports, or from an exported manifest
- 👥 **Users & global roles**: create global roles with permissions, create users and give them global roles, additively or as the exact set; skip SSO users until their first login and delete offboarded users; add or remove global roles on every user matching a rule (for example "every admin is also an auditor") without naming them
- 🚪 **Login options**: choose the preferred login mode (OAI-Secure, basic or single sign-on) and configure basic restrictions, OAI-Secure sessions and SSO generated from a provider's OpenID Connect discovery URL, with safeguards against locking anyone out
- 🏭 **Inventory roles**: define inventory roles (permissions on alarms, operations, measurements, ...) and give users these roles on specific device groups, for least-privilege access per site; opt in per user to make the listed roles their exact inventory access
- 📡 **SmartREST 2.0 templates**: sync template collections from JSON files exported by the platform, matched by external identity, updated only when the templates differ (order-insensitive)
- 🧬 **Digital Twin Manager definitions**: create and update property and asset definitions (plus measurement, event and alarm definitions) inline or from model files, in dependency order, with optional pruning of definitions the manifest no longer declares
- 🧪 **Smart functions**: deploy Data Preparation rules from package folders or exported `.tar.gz` archives, only when the code, configuration or tests changed, and report deployment errors
- 🏢 **Target tenants**: apply one manifest to all child tenants, an explicit list, or tenants matching a selector, with per-tenant credentials resolved automatically
- 🧷 **Composable manifests**: `include` shared base files (e.g. company-wide retention rules, global roles, certificates) from per-environment or per-customer manifests
- 🏗️ **Child tenant provisioning**: declare child tenants (domain, company, admin, contact, custom properties, subscriptions) and create them from the parent tenant, then configure them with the rest of the manifest in the same run
- 🔎 **Dry-run**: preview every change before applying
- 🧾 **Run reports**: JSON and Markdown reports of what a run changed per tenant, for CI pipelines and audits, plus `--fail-on-change` for drift checks (exit code `2` when something changed)
- 🤖 **AI agents**: an agent skill (a Claude Code plugin, also installable with `c8y tenant-sync skill`), JSON output of `validate` and `run`, and the schema in small pieces, so agents such as Claude Code can configure and apply manifests safely, see [Using tenant-sync with AI agents](#using-tenant-sync-with-ai-agents)
- 🔐 **Env var expansion**: `${VAR}` references in the manifest (e.g. GitHub tokens); `$$` is a literal `$`
- 🔑 **Secret references**: `valueFrom`, `passwordFrom` and `tokenFrom` take secrets from environment variables or generated values, as readable fields which sops leaves unencrypted
- 🎲 **Generated values**: `${generate:NAME}` creates random values (e.g. initial passwords), stores them in a secrets file (sops encrypted when possible) and masks them in all output
- 🔒 **SOPS**: manifests encrypted with [SOPS](https://github.com/getsops/sops) (age, PGP, cloud KMS, Vault) are decrypted automatically
- 📤 **Export**: create a manifest from an existing tenant (tenant options, alarm mapping, feature toggles, retention rules, the Cumulocity CA, subscribed microservices, the device group tree, smart groups, global roles, inventory roles, login options, software, firmware, configuration, Digital Twin Manager definitions, smart functions and Deployment Manager deployments)

## Installation

Install the extension with go-c8y-cli (requires a go-c8y-cli version with binary extension support). The binary for your platform is downloaded from the latest GitHub release:

```bash
c8y extensions install reubenmiller/c8y-tenant-sync
```

Update it later with:

```bash
c8y extensions update tenant-sync
```

## Usage

The CLI follows the usual init → validate → run workflow:

```bash
# 1. Create a manifest (minimal skeleton; use --full for the annotated example)
c8y tenant-sync init

# 2. Validate it (schema only; --check-sources also resolves every source)
c8y tenant-sync validate tenant.yaml
c8y tenant-sync validate tenant.yaml --check-sources

# 3. Preview, then apply
c8y tenant-sync run tenant.yaml --dry
c8y tenant-sync run tenant.yaml
```

`run` uses the active go-c8y-cli session (`init` and `validate` work offline). c8y global flags placed **before** the extension name are applied by c8y, so you can pick another session or turn on dry run for a single call:

```bash
# Run against another session in dry run mode
c8y --session customer1.json --dry tenant-sync run tenant.yaml
```

Flags placed after the extension name (such as `--manifest`, `--replace`, `--verbose` and `--debug`) are passed to tenant-sync unchanged.

More examples:

```bash
# Only sync specific sections
c8y tenant-sync run tenant.yaml --only firmware,deviceProfiles

# Merge several manifests in order (later files win; see "Composing manifests")
c8y tenant-sync run base.yaml prod.yaml --dry

# Replace existing version binaries (instead of skipping existing versions)
c8y tenant-sync run tenant.yaml --replace

# Apply to all child tenants without the confirmation prompt
c8y tenant-sync run tenant.yaml --all-children --force

# Sync multiple tenants from the same manifest (one session per tenant) ...
c8y --session tenant-a.json tenant-sync run tenant.yaml
c8y --session tenant-b.json tenant-sync run tenant.yaml

# ... or apply to other tenants in one run from the parent tenant
# (see "Target tenants" below)
c8y tenant-sync run tenant.yaml --all-children
```

Tab completion (commands, flags, `--only` sections and manifest files) works through c8y's own completion.

Like the c8y built-in commands, every command shows its examples with `--examples`:

```bash
c8y tenant-sync init --examples
c8y tenant-sync run --examples
```

### Session and authentication

c8y passes the active session to the extension as environment variables. tenant-sync reads:

| Variable | Use |
|----------|-----|
| `C8Y_HOST` / `C8Y_BASEURL` / `C8Y_URL`, `C8Y_TENANT`, `C8Y_USER` / `C8Y_USERNAME` | Tenant to connect to |
| `C8Y_TOKEN` | Bearer token of the session (used first) |
| `C8Y_PASSWORD` | Basic auth password, when set in your environment |
| `C8Y_HEADER_AUTHORIZATION` | Authorization header of the session, used when there is no token or password (c8y does not pass the session password to extensions) |
| `C8Y_SETTINGS_DEFAULTS_DRY` | Set by `c8y --dry`; turns on dry run |
| `C8Y_SETTINGS_DEFAULTS_INSECURE` | Set by `c8y --insecure`; skips TLS verification |

The binary also runs on its own (for example in CI) with the same `C8Y_*` variables, see [CI/CD Integration](#cicd-integration).

### Commands

| Command | Description |
|---------|-------------|
| `init [path]` | Create a new manifest (default: `tenant.yaml`) and the `packages` folder next to it, which the manifest syncs software from (skipped while empty). `--full` writes the fully annotated example instead, `--force` overwrites |
| `validate [path]` | Validate the manifest schema (strict: unknown fields are errors). `--check-sources` also resolves local paths and GitHub releases. `-o json` prints the result as one JSON document, with the path and a hint for every error |
| `run [path]` | Apply the manifest to the tenant (alias: `apply`) |
| `schema` | Generate the JSON schema for the manifest (`--output-file file` to write to a file). `--list-sections` lists the sections, `--section <path>` prints the schema of one section or field (`-o text` for a compact summary with an example), see [IDE completion](#ide-completion-json-schema) |
| `export` | Create a manifest from the current state of the tenant (`--output-file file` to write to a file), see [Exporting a tenant](#exporting-a-tenant) |
| `bundle [path] --output-file file` | Package a manifest with the files it uses into a `.tar.gz` or `.zip` bundle, see [Bundles](#bundles) |
| `import msd` | Create a manifest from a microservice-deployer configuration (`--env-file file`, or the environment), see [Importing a microservice-deployer configuration](#importing-a-microservice-deployer-configuration) |
| `skill` | Print the agent skill for AI coding agents, or install it with `--output-dir .claude/skills`, see [Using tenant-sync with AI agents](#using-tenant-sync-with-ai-agents) |

### Run flags

| Flag | Default | Description |
|------|---------|-------------|
| `--manifest` | `tenant.yaml` | Path or http(s) URL of the manifest file, or `-` for stdin; usually given as a positional argument instead (`run tenant.yaml`), see [Remote manifests](#remote-manifests) and [Manifest from stdin](#manifest-from-stdin) |
| `--allow-remote-commands` | | Run the hooks and commands of manifests fetched from a URL |
| `--dry` | | Preview changes without applying them |
| `--only` | *(all)* | Comma-separated sections to apply: `tenants`, `tenantOptions`, `alarmMapping`, `features`, `retentionRules`, `certificateAuthority`, `trustedCertificates`, `certificateRevocationLists`, `microservices`, `extensions`, `applications`, `deviceGroups`, `smartGroups`, `globalRoles`, `inventoryRoles`, `users`, `globalRoleAssignments`, `loginOptions`, `dashboards`, `software`, `firmware`, `configuration`, `smartrestTemplates`, `digitalTwin`, `smartFunctions`, `deviceProfiles`, `deploymentManager`, `commands` |
| `--replace` | | Replace existing version binaries, configuration files and application binaries, also when the version or content is unchanged |
| `--force`, `-f` | | Do not prompt for confirmation (also `C8Y_SETTINGS_DEFAULTS_FORCE=true`); ignored with `--confirm`, see [Confirmation](#confirmation) |
| `--confirm` | | Prompt for confirmation, also when the run changes only the current tenant (also `C8Y_SETTINGS_DEFAULTS_CONFIRM=true`) |
| `--concurrency` | `5` | Concurrent software version uploads per target tenant (1–20); with `--workers`, the worst case is the product of both |
| `--workers` | `1` | Number of target tenants applied at the same time (1–20; overrides `C8Y_SETTINGS_DEFAULTS_WORKERS` and `targets.workers`), the same flag go-c8y-cli uses for its own workers, see [Applying targets concurrently](#applying-targets-concurrently) |
| `--target` | | Apply to a tenant referenced by ID or domain; repeatable or comma-separated (overrides the manifest `targets` section) |
| `--all-children` | | Apply to all child tenants of the current tenant (overrides the manifest `targets` section) |
| `--target-selector` | | Apply to tenants matching criteria, e.g. `domain=*.example.com,company=ACME` (overrides the manifest `targets` section) |
| `--ignore-targets` | | Ignore the manifest `targets` section and apply the manifest to the current tenant only; can't be combined with the other target flags |
| `--secrets-file` | `<manifest>.secrets.yaml` | File which stores the values of `${generate:NAME}` references, see [Generated values](#generated-values) |
| `--secrets-encryption` | `auto` | Encrypt the secrets file with sops: `auto` (when sops and a `.sops.yaml` are found), `sops` (required) or `none` |
| `--credentials-mode` | | How credentials for other tenants are obtained: `serviceUser`, `sessions`, `tenantAdmin` or `auto` (overrides the manifest) |
| `--report` | | Write a report of the run to a file (`.json` or `.md`); repeatable. `github` appends the Markdown report to `$GITHUB_STEP_SUMMARY`; `-` writes the JSON report to stdout (the other output then goes to stderr). See [Run reports](#run-reports) |
| `--report-format` | *(from the extension)* | Format of the `--report` files: `json` or `markdown` |
| `--github-summary` | `true` | Inside GitHub Actions, append the Markdown report to the step summary; `--github-summary=false` turns it off. No effect elsewhere |
| `--fail-on-change` | | Exit with code `2` when any item was created, updated, deleted or planned and nothing failed (drift check); errors still exit `1`, see [Exit codes](#exit-codes) |
| `--retries` | `3` | How often a failed request is retried (0–10; `0` turns retries off), see [Retries and timeouts](#retries-and-timeouts) |
| `--timeout` | | Time limit of a single request, e.g. `10m` (default: no limit for platform requests, `30m` for downloads), see [Retries and timeouts](#retries-and-timeouts) |
| `--on-error` | `stop` | What to do after a target tenant stops with an error: `stop` starts no further tenants, `continue` applies the others too and reports all errors at the end. A failed item never stops the run, see [Continuing after a failed target](#continuing-after-a-failed-target) |
| `--retry-failed` | `0` | After the run, apply the sections with failed items again, up to this many times (0–10), see [Retrying failed items](#retrying-failed-items) |
| `--retry-failed-delay` | `30s` | Wait before the first `--retry-failed` retry, doubled for each further one (at most 5m) |
| `--wait` | `none` | Wait until the microservices uploaded in the run are ready: `none`, `deferred` or `blocking`; the default for entries without `wait.mode`, see [Waiting until a microservice is ready](#waiting-until-a-microservice-is-ready) |
| `--progress` | | Show the live progress view on stderr, also where it would be off (stderr not a terminal, CI, `--verbose`), see [Progress output](#progress-output) |
| `--noProgress` | | Print plain output without the live progress view; can't be combined with `--progress`. The go-c8y-cli setting `C8Y_SETTINGS_DEFAULTS_NOPROGRESS=true` does the same |
| `--verbose` | | Detailed logging (turns the live progress view off unless `--progress` is given) |
| `--debug` | | Verbose logging + HTTP request/response details (turns the live progress view off unless `--progress` is given) |

Sections are applied in a fixed order: child tenants (once, before the targets are resolved), tenant options, features, retention rules, Cumulocity CA, trusted certificates, certificate revocation lists, microservices, extensions, web applications, device groups, global roles, inventory roles, users, login options, software, firmware, configuration, SmartREST templates, device profiles, then commands. So users can be given roles created in the same run, profiles can reference repository items synced in the same run, and custom commands can build on everything the manifest declares.

### Retries and timeouts

Requests which fail for a short time, such as a dropped connection, a proxy restart or a tenant which is busy, are retried, so one hiccup does not fail the item:

- Downloads (GitHub, Cloudsmith and http sources) and idempotent platform requests (`GET`, `PUT`, `DELETE`) are retried on connection errors, timeouts and HTTP `408`, `429` and `5xx` responses (except `501`). Requests which create something (`POST`), such as a binary upload, are never retried, since repeating them could create the item twice.
- The wait doubles with every retry (from 1s for downloads and 2s for platform requests, up to 30s), or is what a `Retry-After` header asks for (for downloads at most 2 minutes).
- A download which breaks off midway resumes where it stopped with a `Range` request, when the server supports ranges (`Accept-Ranges: bytes`). Otherwise the download fails and the item is reported as failed.

`--retries` sets how often a request is retried (default `3`, `0` turns retries off), and `--timeout` limits each attempt of a request, including the transfer of its body. A request which runs out of time is retried like a failed one. Without `--timeout`, platform requests have no time limit and a download has 30 minutes. Set the timeout generously when the run uploads large binaries, since an upload which runs out of time fails (and is not retried).

Both can also be set in the manifest; the flags win:

```yaml
requests:
  retries: 5      # 0-10 (default 3)
  timeout: 10m    # Go duration (default: no limit for platform requests, 30m for downloads)
```

A `requests` section of a later file replaces the one of an earlier file (see [Composing manifests](#composing-manifests)).

### Retrying failed items

Request retries cover short failures of single requests. Some failures outlast them, or can't be retried as a request: an upload (`POST`) which breaks off, an outage of a few minutes, a section which stopped with an error before the later sections ran, or an item which needs another one that failed earlier in the run.

`--retry-failed N` applies the failed parts of the run again, up to `N` more times:

```sh
c8y tenant-sync run tenant.yaml --retry-failed 2 --report report.json
```

- Only the sections with failed items run again, and only for the target tenants they failed in. A section stopped by an error runs again together with every section after it, and targets the run never reached run in full.
- Items which succeeded are not changed again: a section compares the tenant with the manifest, so it finds them unchanged.
- Commands run only the failed group again, from the failed action on. Actions which succeeded don't run twice.
- Hooks around what runs again (the `pre` and `post` hooks of the target and of the section) run again. A failed hook is never retried, and a failing `pre` hook ends the run without retries (with [`--on-error continue`](#continuing-after-a-failed-target), only the target whose hook failed is not retried).
- A microservice which didn't become ready (see [Waiting until a microservice is ready](#waiting-until-a-microservice-is-ready)) is not retried, since the retry would deploy the version which just failed to start.
- The retries wait `--retry-failed-delay` (default `30s`) before the first retry, doubled for each further one, at most 5 minutes. Nothing is retried with `--dry`.

The console shows every attempt. The report lists each item once, with the result of its last attempt and, for an item which failed at least once, the number of attempts (`attempts` in JSON, `created (2 attempts)` in Markdown).

### Run reports

`--report FILE` writes a record of the run: what changed per tenant, what failed, and the counts per action. The format comes from the file extension (`.json` or `.md`), or from `--report-format json|markdown`, which applies to all `--report` files. Repeat the flag to write both formats in one run:

```sh
c8y tenant-sync run tenant.yaml --report report.json --report report.md
```

- The report is written in dry-run mode and also when items fail or the run is aborted (e.g. by a failing pre hook). A report file is not written when the run stops before syncing, e.g. for an invalid manifest; `--report -` is (see below).
- Secrets are masked (`***`) in every field, like in the console output.
- Missing parent directories are created. A report which cannot be written is reported and makes a successful run fail; it never replaces the error of a failed run.
- Inside GitHub Actions (`GITHUB_ACTIONS=true` and `GITHUB_STEP_SUMMARY` set), the Markdown report is appended to the job's step summary automatically, also in dry-run and when the run fails. Turn it off with `--github-summary=false`. The step summary is a file owned by the runner, so the report is only ever appended, and a failure to write it prints a warning without failing an otherwise successful run.
- `--report github` requests the step summary explicitly (also with `--github-summary=false`). Then a write failure fails the run like any other `--report` file. The summary is written at most once per run, also when both apply. Outside GitHub Actions, where `GITHUB_STEP_SUMMARY` is not set, `--report github` is skipped with a notice.
- `--fail-on-change` exits with code `2` and `changes detected: N item(s) created, updated or planned` when the run changed (or, in dry-run, would change) anything and no item failed (see [Exit codes](#exit-codes)). Combined with `--dry` it is a drift check: the job fails when the run would write or check at least one item. Most sections do not read the tenant in a dry run and list their work as `planned` every time (see [What a dry run compares](#what-a-dry-run-compares)). Executed hook commands do not count as changes.

`--report -` writes the report to stdout: JSON, or Markdown with `--report-format markdown`. Everything the run prints for humans (banner, progress, summary) then goes to stderr, so stdout holds only the report and can be piped into `jq` or read by an AI agent. It can be combined with report files; only one `-` is allowed. A run which stops before it syncs anything (invalid manifest, missing session, run not confirmed) still writes a short report to stdout, with `error` set, `summary.status` `failed` and no results:

```sh
c8y tenant-sync run tenant.yaml --dry --fail-on-change --report - --noProgress > report.json
```

The JSON report:

```json
{
  "formatVersion": 1,
  "toolVersion": "1.4.0",
  "manifest": "tenant.yaml",
  "host": "https://example.cumulocity.com",
  "startTime": "2026-11-19T21:43:28.296Z",
  "durationSeconds": 3.2,
  "dryRun": false,
  "summary": {
    "status": "failed",
    "total": 3,
    "changes": 1,
    "counts": { "created": 1, "failed": 1, "unchanged": 1 }
  },
  "results": [
    { "tenant": "t100", "section": "tenantOptions", "item": "configuration/my.setting", "action": "created" },
    { "tenant": "t100", "section": "retentionRules", "item": "MEASUREMENT/*/*/*", "action": "unchanged" },
    { "tenant": "t200", "section": "users", "item": "svc@example.com", "action": "failed", "detail": "create user", "error": "..." }
  ]
}
```

| Field | Description |
|-------|-------------|
| `formatVersion` | Shape version of the report (`1`); changed only for a breaking change, new fields can be added at any time |
| `toolVersion` | Version of tenant-sync |
| `manifest` | Manifest path as given |
| `host` | Cumulocity host of the session (omitted in dry-run without a session) |
| `startTime`, `durationSeconds` | When the sync started (UTC) and how long it took |
| `dryRun` | `true` for a dry run (all changes are `planned`) |
| `error` | Why the run was aborted, e.g. a failing pre hook, or with `--on-error continue` the errors of all target tenants which stopped, one per line (omitted otherwise) |
| `summary.status` | `success`, or `failed` when an item failed or the run was aborted |
| `summary.total`, `summary.changes`, `summary.counts` | Number of items, of created/updated/planned items, and of items per action (`created`, `updated`, `unchanged`, `skipped`, `executed`, `planned`, `failed`) |
| `results[].tenant` | Target tenant; only set when the run covers tenants other than the current one ([target tenants](#target-tenants)) |
| `results[].section`, `item`, `action`, `detail`, `error` | The item as shown in the console output; `detail` and `error` are omitted when empty |
| `results[].delete` | `true` when the result deletes or removes something, or would in a dry run (`deleted` results, and `planned` results such as `delete if it exists` or `delete: not listed, mode exact`); omitted otherwise |
| `sections[]` | Elapsed time (`section`, `durationSeconds`) of the sections which run once per run, such as `tenants` |
| `targets[]` | Elapsed time of each target tenant (`tenant`, `durationSeconds`) and of each of its sections (`sections[].section`, `sections[].durationSeconds`), in the order the targets started; summed over the attempts of a run with `--retry-failed` |

The Markdown report has a heading with the status, the run details, a table of counts, and a table of the changed and failed items. Unchanged items are collapsed in a `<details>` block. With several tenants the items are grouped under a heading per tenant, with the time the tenant took.

#### What a dry run compares

A dry run records every write as `planned`. Only `alarmMapping`, `smartGroups`, `dashboards`, `loginOptions`, `inventoryRoles`, `users`, `globalRoleAssignments` and `deploymentManager` read the tenant in a dry run and report `unchanged` when nothing differs. The other sections, including `software`, `firmware`, `microservices`, `applications` and `tenantOptions`, list the work they would do or check as `planned` on every dry run, also right after a successful apply. For a microservice with `subscribed: auto`, a dry run reads only the tenant of the session. A dry run does not resolve [target tenants](#target-tenants) either: the results show the selection, such as `all child tenants`.

In GitHub Actions the step summary is written automatically. Upload the JSON report as an artifact, also when the sync fails:

```yaml
      - run: go run github.com/reubenmiller/c8y-tenant-sync@latest run tenant.yaml --report tenant-sync-report.json
        env:
          C8Y_BASEURL: ${{ secrets.C8Y_BASEURL }}
          C8Y_TENANT: ${{ secrets.C8Y_TENANT }}
          C8Y_USERNAME: ${{ secrets.C8Y_USERNAME }}
          C8Y_PASSWORD: ${{ secrets.C8Y_PASSWORD }}
      - uses: actions/upload-artifact@v4
        if: always()
        with:
          name: tenant-sync-report
          path: tenant-sync-report.json
```

### Secrets with SOPS

Manifests can be encrypted with [SOPS](https://github.com/getsops/sops), so secrets such as user passwords, tenant option values or GitHub tokens can be kept in git. tenant-sync detects encrypted manifests (by the `sops` section which SOPS adds) and decrypts them with the `sops` executable before applying them, so every key type SOPS supports works with your existing SOPS setup (for example `SOPS_AGE_KEY_FILE` for age keys). Plain manifests don't need `sops`.

Encrypt only the secret fields, so the rest of the manifest stays readable and reviewable. For example with a `.sops.yaml` next to the manifest:

```yaml
# .sops.yaml
creation_rules:
  - path_regex: tenant\.yaml$
    encrypted_regex: ^(password|value|token|content)$
    age: age1...your-public-key
```

```bash
sops --encrypt --in-place tenant.yaml   # encrypt (or edit it with: sops tenant.yaml)
c8y tenant-sync validate tenant.yaml    # decrypts with your key
c8y tenant-sync run tenant.yaml
```

- `sops` must be installed (or set `TENANT_SYNC_SOPS` to its path) wherever an encrypted manifest is validated or applied, including CI.
- `${VAR}` references are expanded after decryption, so both can be combined.
- Editors with the manifest schema accept the `sops` section.
- Use [secret references](#secret-references) (`valueFrom`, `passwordFrom`, `tokenFrom`) for values from the environment or generated values: they are separate fields, so they stay readable while literal secrets are encrypted.

See the **[SOPS guide](docs/sops.md)** for the full setup: installing sops and age, creating a key, `.sops.yaml` rules for manifests and secrets files, reading generated values, sharing with a team, CI, and troubleshooting.

### Secret references

Fields which hold secrets can reference their value instead of containing it:

| Field | Instead of | References |
|-------|------------|------------|
| `tenantOptions[].valueFrom` | `value` | `env`, `generate` (and `application`, `device`) |
| `users[].passwordFrom` | `password` | `env`, `generate` |
| `sources.<name>.http.passwordFrom` | `sources.<name>.http.password` | `env`, `generate` |
| `tenants[].adminPasswordFrom` | `adminPass` | `env`, `generate` |
| `github.tokenFrom` (any GitHub source) | `github.token` | `env`, `generate` |
| `loginOptions.sso.clientSecretFrom` | `loginOptions.sso.clientSecret` | `env` (the provider issues the secret, so `generate` is refused) |

```yaml
tenantOptions:
  - category: integration
    key: api.secret
    valueFrom:
      env: INTEGRATION_SECRET        # an environment variable

users:
  - email: svc-dashboard@example.invalid
    passwordFrom:
      generate: svc-dashboard-password # a generated value (NAME or NAME:LENGTH)

software:
  - source:
      github:
        repo: owner/private-packages
        tokenFrom:
          env: PRIVATE_REPO_TOKEN
```

- `env` must name an environment variable which is set and not empty when the manifest is applied (also in a dry run); otherwise the run fails before changing anything. `validate` only checks the references, so it works without the variables.
- `generate` works like `${generate:NAME}`: the value is generated once and stored in the [secrets file](#generated-values).
- The values are masked in the output, like all secrets.
- Compared to `${VAR}` in the field itself, a reference is a separate field: the schema validates it, and [sops rules](docs/sops.md#secret-references-and-encrypted_regex) such as `encrypted_regex: ^(value|password|token)$` only encrypt literal secrets, while references stay readable. `${VAR}` keeps working in every field.

### Generated values

`${generate:NAME}` (or `${generate:NAME:LENGTH}`) is replaced with a random value, for example as the initial password of a user with a placeholder email address, or as a value which only the tenant needs to know:

```yaml
users:
  - email: svc-dashboard@example.invalid
    password: ${generate:svc-dashboard-password}

tenantOptions:
  - category: integration
    key: api.secret
    value: ${generate:integration-secret:32}
```

- **Values are stable.** A value is generated the first time a name is used and stored in the secrets file (`tenant.yaml` → `tenant.secrets.yaml`, or `--secrets-file`). Later runs reuse the stored value, so the run stays idempotent (e.g. the tenant option is not changed on every run). The same name always gets the same value, also across target tenants.
- **Values are kept.** The secrets file is saved after every run which generated values (also when the run failed, since a value may already have been used), with permissions `0600`. Each entry records when it was generated and for which host and tenant ID (looked up from the platform when the session has no tenant ID). The run reports the names of new values, never the values.
- **Encryption.** With `--secrets-encryption auto` (default), the secrets file is encrypted with [SOPS](docs/sops.md#encrypt-the-secrets-file-of-generated-values) when `sops` is installed and a creation rule of the nearest `.sops.yaml` (in the folder of the secrets file or a parent folder) matches it, and an encrypted secrets file stays encrypted. `sops` requires encryption, and `none` always writes a plain file. If encryption fails, the values are saved unencrypted (`0600`) and the run fails, so no value is lost.
- **Masking.** Generated values, user and tenant admin passwords and GitHub tokens are replaced with `***` in all output, including the request bodies printed by `--debug`.
- **Passwords are only set when a user is created.** The result line says `initial password from ${generate:NAME}`, or `generated password ... not applied (the user already exists)` when a new value was generated for an existing user.
- Values are 24 characters by default (12 to 128 with `:LENGTH`), start with a letter and contain lowercase and uppercase letters, digits and one of `-_.+=^~`, which satisfies the Cumulocity password rules.
- References in YAML comments are ignored, and `$${generate:NAME}` is a literal `${generate:NAME}`. A dry run doesn't generate values (it shows `<generated:NAME>`), and `validate` checks the references.
- `init` adds `*.secrets.yaml` to `.gitignore`. Only commit a secrets file when it is encrypted.

### Exporting a tenant

`export` reads the tenant of the active session and writes a manifest which describes it, as a starting point for managing an existing tenant, or for copying its settings to other tenants:

```bash
c8y tenant-sync export --output-file tenant.yaml
c8y tenant-sync run tenant.yaml --dry   # nothing to change on the same tenant
```

| Section | What is exported |
|---------|------------------|
| `tenantOptions` | All tenant options, except credentials (`credentials.*` keys are never exported) and the alarm mapping (the `alarm.type.mapping` category, exported as `alarmMapping`) |
| `alarmMapping` | The alarm mapping, sorted by type |
| `features` | Feature toggles set for the tenant (`--all-features` exports all toggles with their current state) |
| `retentionRules` | All retention rules |
| `certificateAuthority` | Whether the Cumulocity CA is enabled, if the tenant has one |
| `microservices` | Microservices the tenant is subscribed to but does not own, such as the built-in microservices |
| `applications` | Web applications the tenant is subscribed to but does not own, such as the built-in Cockpit and Device Management applications |
| `deviceGroups` | The tree of device groups with name and description. Other fragments and the devices in the groups are not exported. A group with several parent groups is exported below one of them |
| `smartGroups` | The smart groups with name, description and query, sorted by name. The `table` settings are only exported when they differ from the UI default: `columns` when the table has columns and `pageSize` when it is not 20. The hidden helper groups which the UI creates, for example for bulk operations (`c8y_IsDynamicGroup.invisible`), are not exported. Export fails with the IDs if several visible smart groups have the same name |
| `globalRoles` | All global roles, including the built-in ones, with their description and permissions |
| `inventoryRoles` | All inventory roles with their permissions (the inventory roles of users are exported in the opt-in `users` section) |
| `users` | **Opt-in**: only exported with `--only users`, never in a plain export. See [Exporting users](#exporting-users) |
| `loginOptions` | The preferred login mode, the basic authentication restrictions, the OAI-Secure session, and the SSO login option as the discovery URL of its issuer with the client ID, scopes and claim and access mappings (group and application IDs as names). The client secret is never exported: it is replaced by `clientSecretFrom: {env: SSO_CLIENT_SECRET}`. The export notes on stderr when the discovery URL derived from the issuer does not work (some providers, such as Azure AD v1, serve it elsewhere), leaves out an SSO option without issuer, and leaves out `preferred: sso` when there are no access mapping rules (which `validate` requires). A mapped group or application which cannot be read fails the export |
| `dashboards` | **Opt-in** and **experimental**: only exported with `--only dashboards`. The device type dashboards with their settings, widgets, applications and global roles, without the IDs of the tenant. Widgets with an uploaded image or Markdown file are only exported with `--dashboard-files`. What can't be exported is listed on stderr. Other dashboards and reports are not exported. See [Dashboards](#dashboards-experimental) |
| `software`, `firmware` | The versions which link to an external URL or have an empty URL, as [explicit entries](#explicit-entries). Versions with an uploaded file are not exported, see [Exporting the repositories](#exporting-the-repositories) |
| `configuration` | The configuration items which link to an external URL or have no URL. Uploaded text files are exported with `--configuration-content` |
| `digitalTwin` | The tenant's own property and asset definitions. Library definitions and definitions shared from the enterprise tenant are not exported, and neither are fields the server generates (such as `$schema`) or maintains (such as `lastUpdated`). Other custom fields, such as an asset definition's `icon`, are exported as `fragments` |
| `smartFunctions` | The deployed Data Preparation rules as [inline rules](#inline-rules), with their code and tests. Drafts and the AI chat history are not exported |
| `deploymentManager` | **Private preview.** The deployments with their settings, `activeVersion` and versions (drafts included), in the order the versions were created. The gate progress (opened steps, approvals) is left out of the gate configuration. Skipped with a note on stderr when the tenant has no Deployment Manager |

| Flag | Description |
|------|-------------|
| `--output-file` | Write the manifest to a file instead of stdout |
| `--only` | Comma-separated sections to export (default: all of the above except `users` and `dashboards`, which are opt-in). |
| `--all-features` | Export all feature toggles, not only the ones set for the tenant |
| `--configuration-content` | Download the uploaded files of the configuration repository and write their text into the manifest |
| `--dashboard-files` | Directory to write the uploaded images and Markdown files of dashboard widgets to (experimental) |
| `--force` | Overwrite the output file and the files in `--dashboard-files` |

`$` in exported values is written as `$$`, so values are not expanded as environment variables when the manifest is loaded. This includes smart function code: a JavaScript template literal such as `${data.name}` appears as `$${data.name}` in the manifest and is deployed unchanged.

A tenant without the Digital Twin Manager or Data Preparation skips that section with a note, so a full export also works there.

Review the manifest before applying it to other tenants: tenant options can contain values which only apply to the exported tenant.

#### Exporting the repositories

Every software and firmware version becomes one explicit entry. Applying the export to the same tenant changes nothing.

What the manifest can't describe is left out. The export lists it on stderr, with one line per reason and the names of the first items:

```
⚠ software: 12 not exported (the file is uploaded to Cumulocity; add the version with a source): my-agent [apt] 1.0.0, my-agent [apt] 1.1.0, ...
```

- **Uploaded software and firmware**: the manifest would not have the file, so another tenant would get versions which devices can't install. Add these versions with a [source](#sources).
- **Uploaded configuration files**: with `--configuration-content`, text files (UTF-8, up to 256 KiB) are exported as inline `content`. Such files can contain passwords, so review the manifest, and [encrypt it with SOPS](#secrets-with-sops) if needed, before you commit it.
- **Items a run could not find again**: software without a `softwareType`, and items with the same name as an earlier one. Software counts as the same when the name, type and device type match, and configuration when the name and type match.
- **Everything else**: items without versions, firmware patches, and URLs which are not absolute.

A tenant with many versions gives a long manifest. Use `--only` to leave the repositories out.

#### Exporting users

The `users` section contains personal data (user names and email addresses), so it is only exported when it is named in `--only`:

```bash
c8y tenant-sync export --only users --output-file users.yaml
c8y tenant-sync export --only deviceGroups,inventoryRoles,users --output-file access.yaml
```

Each user is exported with:

- `userName`, and `email`, `firstName` and `lastName` when they are set. Passwords, phone numbers and other personal fields are never exported.
- `ifMissing: skip`, so applying the export never creates accounts: a user who does not exist in the target tenant is reported as skipped.
- `enabled: false` for a disabled user (`enabled` is left out for enabled users).
- `globalRoles`: the names of the user's global roles, sorted.
- `inventoryRoles`: the user's inventory roles by device group, sorted by group and role name. Several assignments on one group are merged into one entry. A group is written by its name when the name is unique, otherwise as the shortest `Parent/Child` path which is unique.

The role lists are written as plain lists, so the export uses the default additive mode (see [Additive and exact lists](#additive-and-exact-lists)), and `state` is not written. Applying the export to the same tenant changes nothing.

Not exported:

- Microservice service users (user names starting with `service_`) and device users (`device_*`, which the API does not list).
- Inventory roles on managed objects which are not device groups (the users section only targets device groups), and roles which cannot be found. The export notes each of them on stderr.

A group whose name and paths are all ambiguous (for example two root groups with the same name) is written as its path with a note on stderr: rename one of the groups or fix the entry by hand.

```yaml
users:
  - userName: berlin-ops@example.com
    ifMissing: skip
    email: berlin-ops@example.com
    firstName: Berlin
    lastName: Ops
    globalRoles:
      - business
      - operators
    inventoryRoles:
      - group: Berlin
        roles:
          - Reader
      - group: Europe/Plant A   # "Plant A" also exists below Asia
        roles:
          - Reader
          - Site operator
```

## The Manifest

See [tenant.example.yaml](tenant.example.yaml) for a complete annotated example.

### IDE completion (JSON schema)

A JSON schema for the manifest is published at [tenant.schema.json](tenant.schema.json) and is generated from the Go types (`c8y tenant-sync schema`). Reference it from the first line of your manifest to get code completion, inline documentation and validation in editors with YAML language server support (VS Code [YAML extension](https://marketplace.visualstudio.com/items?itemName=redhat.vscode-yaml), JetBrains, Neovim, ...):

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/reubenmiller/c8y-tenant-sync/main/tenant.schema.json
```

Manifests created with `c8y tenant-sync init` include this line already. To use a local copy instead (e.g. offline or pinned to your binary's version):

```bash
c8y tenant-sync schema --output-file tenant.schema.json
```

```yaml
# yaml-language-server: $schema=./tenant.schema.json
```

The schema encodes the same rules as `c8y tenant-sync validate`: unknown fields are rejected, required fields are enforced, and each `source` must set exactly one of `path`, `url` or `github`. A test keeps the committed schema file in sync with the Go types.

The full schema is large. To read one section at a time, for example in a terminal or from an AI agent:

```bash
# The top-level sections with their type and description (-o json for JSON)
c8y tenant-sync schema --list-sections

# The fields, types and rules of a section, with an example from the annotated example manifest
c8y tenant-sync schema --section software -o text

# A self-contained JSON schema of one section or field (only the definitions it references)
c8y tenant-sync schema --section software.source
```

Lists and [additive or exact lists](#additive-and-exact-lists) are stepped into automatically, so `--section users.globalRoles` describes the field of a user entry.

### Composing manifests

A manifest can include other manifest files with a top-level `include` list. This keeps shared settings (company-wide retention rules, global roles, trusted certificates) in one base file which per-environment or per-customer manifests reuse:

```
manifests/
├── base/
│   ├── common.yaml          # retention rules, global roles, certificates
│   └── certs/company-ca.pem
├── dev.yaml
├── prod.yaml
└── customer-a.yaml
```

```yaml
# prod.yaml
include:
  - base/common.yaml                  # a path relative to this file
  - path: "customers/*.yaml"          # or a glob pattern
  - path: local-overrides.yaml        # skipped when the file does not exist
    optional: true

tenantOptions:
  - category: configuration
    key: system.timezone.default
    value: Europe/Berlin
```

```bash
c8y tenant-sync validate prod.yaml   # lists the included files
c8y tenant-sync run prod.yaml --dry
```

Rules:

- **Paths**: include paths and glob patterns (`*`, `?`, `[...]`) are relative to the including file. Glob matches are merged sorted by name. A missing file, or a glob which matches nothing, is an error unless the entry sets `optional: true`. Included files can include other files; a cycle is an error which names the chain (`include cycle: prod.yaml -> base/common.yaml -> prod.yaml`). A file reached more than once (e.g. a base included by two files) is merged once, at its first position.
- **Same pipeline**: every included file is decrypted with sops when it is encrypted, `${VAR}` and `${generate:NAME}` references are expanded (with the same secrets file as the main manifest), and it is validated on its own. Validation errors name the file, e.g. `base/common.yaml: invalid manifest: ...`.
- **Relative paths**: relative `source.path` values in an included file are resolved against the directory of that file, not the main manifest. Hooks and commands declared in an included file run from that file's directory.
- **Merge order**: the included files are merged first, in the listed order, then the content of the including file.
  - List sections are concatenated.
  - Entries with an identity replace an earlier entry with the same identity, at the position of the earlier entry (the later definition wins). The identities are: tenant options (`category` + `key`), alarm mappings (`type`), features (`key`), retention rules (the selector `dataType`/`fragmentType`/`type`/`source`), microservices, extensions, applications, global roles, inventory roles, device profiles and command groups (`name`) and users (`userName`). The whole entry is replaced; fields are not merged, so a global role redefined in `prod.yaml` must list all its permissions. Microservices are the exception: their entries are merged field by field (the later file's fields win, and the [manifest overrides](#manifest-overrides) are merged per value, with `appendRequiredRoles` combined), so an environment file can add `manifest` to a microservice declared in a base file.
  - Entries without an identity (trusted certificates, certificate revocation lists, software, firmware, configuration and SmartREST templates, which are matched by their files at run time) are all kept and applied in order.
  - `targets`, `certificateAuthority` and `requests` of a later file replace those of earlier files.
  - `alarmMapping.mode` of a later file replaces the mode of earlier files when it sets one (a plain list sets none).
  - `hooks.pre` and `hooks.post` are concatenated, and so are the `pre` and `post` hooks of each section in `hooks.sections`.

Duplicates within a single file are still validation errors, so a duplicate is only resolved by the "later wins" rule when the definitions come from different files. `include` only applies to `validate` and `run`; `export` writes a single file.

#### Several manifests on the command line

`run` and `validate` also accept several manifests, as arguments or as repeated `--manifest` flags (not both in one call):

```bash
c8y tenant-sync run base.yaml prod.yaml --dry
c8y tenant-sync validate base.yaml customer-a.yaml
```

The files are merged in the given order with the same rules as `include`: each file is merged with its own includes first, and later files win. A file given twice, or already included by an earlier file, is merged once. Relative paths, hooks and commands of each file use that file's directory. The default secrets file belongs to the first manifest (`base.yaml` → `base.secrets.yaml`), and the run header lists every manifest. Arguments and repeated `--manifest` values are not split on commas, so file names may contain commas.

When to use which:

- Use `include` when a manifest always needs its base, e.g. `prod.yaml` is never applied without `base/common.yaml`. The composition is then part of the reviewed file, and `run prod.yaml` is enough.
- Use several files on the command line to combine independent manifests per call, e.g. a CI job which applies `base.yaml` with a different customer file for each tenant, or a local overlay file which is not committed.

#### Remote manifests

A manifest can be an http(s) URL, on the command line or in an `include` list. Repository owners can then publish a manifest which users apply directly, without downloading it first:

```bash
c8y tenant-sync run https://raw.githubusercontent.com/org/repo/main/tenant.yaml --dry
```

```yaml
# tenant.yaml
include:
  - https://raw.githubusercontent.com/org/repo/v1.2.0/base.yaml   # pin a tag or commit
tenantOptions:
  - category: configuration
    key: system.timezone.default
    value: Europe/Berlin
```

Rules:

- **Includes**: relative include paths in a remote manifest are resolved against its URL (`base/common.yaml` next to `https://example.com/repo/tenant.yaml` is `https://example.com/repo/base/common.yaml`). A remote manifest can't include local files or glob patterns. `optional: true` skips an include which returns HTTP 404.
- **Sources**: a remote manifest has no local directory, so `source.path` is an error. Use `url`, `github`, `http` or `cloudsmith` sources, or publish a [bundle](#bundles), which carries its files. A remote manifest can't declare [named sources](#http-sources) with credentials, but its entries can use one which a local manifest declares (`http.from`).
- **Hooks and commands**: hooks and `commands` run shell commands on your machine, so they are errors in a remote manifest unless `--allow-remote-commands` is set. They then run from the directory of the main manifest, or the current directory when the main manifest is a URL.
- **Same pipeline**: remote manifests are decrypted with sops and expanded like local files, so `${VAR}` references are filled from your environment. Only apply manifests from sources you trust, and pin a tag or commit in the URL so the content can't change between runs.
- **Secrets file**: when the main manifest is a URL, the default secrets file is in the current directory and named after the URL (`.../prod.yaml` → `prod.secrets.yaml`). Use `--secrets-file` to pick another file.
- **Authentication**: `GITHUB_TOKEN` (or `GH_TOKEN`) is sent to `github.com` and `raw.githubusercontent.com`, so manifests in private repositories work. No credentials are sent to other hosts.

#### Manifest from stdin

Use `-` as the manifest to read it from stdin, for example from another tool which generates or templates the manifest:

```bash
c8y tenant-sync run - --dry < tenant.yaml
envsubst < tenant.tmpl.yaml | c8y tenant-sync run -
```

Rules:

- **Paths**: relative include paths, `source.path` values, hooks and commands are based on the current directory.
- **Hooks and commands**: they run like those of a local file, without `--allow-remote-commands`. stdin is your own input, so only pipe manifests you trust: `curl ... | c8y tenant-sync run -` skips the checks which apply to a [remote manifest](#remote-manifests).
- **Merging**: `-` can be combined with other manifests and is merged at its position, e.g. `run base.yaml -`. stdin is read once, so giving `-` twice merges it once.
- **Encryption**: a manifest encrypted with sops is decrypted like a file.
- **Secrets file**: when the main manifest is `-`, the default secrets file is `tenant.secrets.yaml` in the current directory. Use `--secrets-file` to pick another file.
- **Not for bundles**: `bundle` needs a manifest file.

#### Bundles

A bundle is an archive (`.tar.gz`, `.tgz` or `.zip`) with a manifest and the files it uses: included manifests, certificates, packages, and scripts for hooks and commands. Repository owners publish it, for example as a GitHub release asset, and other manifests include it like any other manifest. Unlike a plain [remote manifest](#remote-manifests), a bundle can use local `source.path` values, because its files travel with it.

Create a bundle with the `bundle` command:

```bash
c8y tenant-sync bundle blueprint.yaml --output-file blueprint.tar.gz --add scripts
```

It adds the manifest, the local manifests it includes, and the files of its local sources (`source.path`), and prints the archive's SHA-256 checksum. Includes from URLs and GitHub releases stay remote. The files used by hooks and commands aren't known to the manifest, so add them with `--add` (a file or a directory, repeatable). All files must be in the manifest's directory or below it, and the default secrets file is never added. The archive is reproducible: the same files give the same checksum. A `.tenant-sync-bundle.yaml` file in the archive names the entry manifest.

To publish a bundle with each release, build it in the release workflow and upload it as an asset (`bundle` needs no Cumulocity session):

```yaml
# .github/workflows/release.yaml (on: release: types: [published])
- run: c8y tenant-sync bundle blueprint.yaml --output-file blueprint-${{ github.ref_name }}.tar.gz --add scripts
- run: gh release upload "${{ github.ref_name }}" blueprint-${{ github.ref_name }}.tar.gz
  env:
    GH_TOKEN: ${{ github.token }}
```

Include a bundle from a GitHub release with the same `github` keys as other sources:

```yaml
include:
  - github:
      repo: org/tenant-blueprints
      release: v1.2.0                 # latest (default) or a tag
      assets: ["blueprint-*.tar.gz"]  # default: *.tar.gz, *.tgz, *.zip
  - path: vendor/certs-bundle.zip     # a local bundle
  - path: https://example.com/releases/blueprint.tar.gz
    sha256: 212fb365858261be6b1bfe0f95ff54564291686a8bc177034414ecf4dce11de9
    manifest: blueprint.yaml          # entry manifest inside the bundle
```

A bundle can also be applied directly:

```bash
c8y tenant-sync run blueprint.tar.gz --dry
c8y tenant-sync run https://example.com/releases/blueprint.tar.gz --dry
```

Rules:

- **Selection**: a `github` include needs exactly one release and exactly one asset. `release` is `latest` or a tag (`tags` patterns and `includePrereleases` work as for sources). Several matching assets are an error; narrow them with `assets`. `optional: true` skips the entry when no release or asset matches. `token`, `tokenFrom.env`, `GITHUB_TOKEN` and `GH_TOKEN` work for private repositories.
- **Entry manifest**: `manifest` names the entry manifest. Without it, the manifest named in `.tenant-sync-bundle.yaml` is used, else `tenant.yaml`, else the only YAML file at the top level. An archive which wraps all files in a single folder (like a GitHub source archive) is searched in that folder.
- **Integrity**: the download of a release asset is checked against the SHA-256 digest GitHub publishes for it (assets uploaded before GitHub added digests have none). `sha256` pins the exact archive for any bundle.
- **Paths**: a bundle is extracted to a temp folder for the run. Its relative paths are resolved inside it, so hooks run from the folder of the bundled file that declares them. A bundle from a URL or GitHub can't reach outside itself: includes and `source.path` values which leave the bundle are errors, and archive entries with `..` or absolute paths are rejected. A local bundle is trusted like local files.
- **Hooks and commands**: hooks and `commands` of a bundle from a URL or GitHub need `--allow-remote-commands`, like those of a remote manifest.
- **Output**: included files are shown as `bundle!path`, e.g. `org/tenant-blueprints@v1.2.0/blueprint.tar.gz!base.yaml`.

### Sources

Every repository entry (`software`, `firmware`, `configuration`), and every microservice, web application and extension, takes a `source` with exactly one of the following (`parent` is for web applications only):

```yaml
source:
  # 1. Local file or directory (directories searched recursively with patterns)
  path: ./packages
  patterns: ["*.deb", "*.rpm"]
```

Relative paths are resolved against the manifest file's directory, so a manifest checked into a repository works no matter where the tool is invoked from.

```yaml
source:
  # 2. GitHub releases
  github:
    repo: owner/repo
    release: latest        # "latest" (default) | "latest-N" e.g. "latest-5" | "all" | a tag e.g. "v1.2.0"
    tags: ["comp-v*"]      # optional: only releases with matching tags; release then selects per pattern
    assets: ["*.wic.xz"]   # glob patterns against asset names
    includePrereleases: false
    linkOnly: false        # true: reference the download URL, don't upload the binary
                           # (default: true for firmware, false for everything else)
    token: ${GITHUB_TOKEN} # optional; falls back to GITHUB_TOKEN / GH_TOKEN env vars
```

```yaml
source:
  # 3. External URL (referenced, not uploaded)
  url: https://example.com/files/config.toml
```

```yaml
source:
  # 4. A file from an http(s) server, downloaded and uploaded (see "HTTP sources" below)
  http:
    from: staging                                # a named source under sources
    path: my-service/1.4.0/my-service-1.4.0.zip  # relative to its baseUrl
```

```yaml
source:
  # 5. Cloudsmith repository (see "Cloudsmith packages" below)
  cloudsmith:
    repo: thinedge/tedge-release   # or https://broadcasts.cloudsmith.com/thinedge/tedge-release
    packages: [tedge, tedge-agent] # names or glob patterns
```

```yaml
source:
  # 6. Web applications only: a copy of the application the tenant uses
  #    (e.g. the one its parent tenant provides), see "Cloning the application of the parent tenant"
  parent: {}
```

Each lookup (a GitHub release list, a Cloudsmith package list) and each download (including the files of `http` sources) happens once per run, however many entries, sections and [target tenants](#target-tenants) use it, and every target gets the same files, so a `latest` selector resolves to the same release for the first and the last target. Before the first target is applied, the run resolves the sources of all the sections it applies and prints a warning (`⚠️  Source can't be resolved ...`) for each source which can't be resolved, before any target is changed (the [`tenants`](#provision-child-tenants) section, which creates the targets, runs before); the entries which use it then fail in each target with the same error. A failed lookup is sent again by a [`--retry-failed`](#retrying-failed-items) retry, except a rate limit which has not reset yet (or whose reset time is unknown): its lookups keep failing at once without a request. Local paths are read again by each target, since a hook may create the files during the run.

When GitHub refuses a request because the rate limit is spent (`403` or `429` with `x-ratelimit-remaining: 0`), the run sends no further requests with the same credentials to the GitHub API (a request with a token counts against the limit of that token, not the one of unauthenticated requests), and every source which needs a new request fails with one error which names the time the limit resets. Responses read before the limit was spent are still used. Unauthenticated requests are limited to 60 per hour: set `GITHUB_TOKEN` (or `GH_TOKEN`, or `github.token`) to raise the limit to 5,000 per hour.

#### HTTP sources

An `http` source downloads a single file from any http(s) server, such as Artifactory, Nexus or a staging server, and uploads it like a local file. The server and its credentials are declared once under `sources`, and every entry refers to it by name:

```yaml
sources:
  staging:
    http:
      baseUrl: https://artifacts.example.com/c8y/
      username: ${RESOURCE_USER}
      passwordFrom: {env: RESOURCE_PASSWORD}

microservices:
  - name: my-service
    source:
      http: {from: staging, path: my-service/1.4.0/my-service-1.4.0.zip}

extensions:
  - name: my-widget-plugin
    source:
      http: {from: staging, path: plugins/my-widget-plugin.zip, version: 2.1.0}
```

| Field | Description |
|-------|-------------|
| `from` | Name of a source under `sources`, whose `baseUrl` and credentials are used |
| `path` | Path of the file, relative to the `baseUrl` of the source (required with `from`) |
| `url` | Full URL of a file which needs no credentials, instead of `from` and `path` |
| `version` | Version of the file when its filename has none |

A named source has a `baseUrl` and optionally a `username` with a `password` or `passwordFrom` (see [Secret references](#secret-references)) for basic authentication.

- **Exact paths.** The source names one file. There is no folder listing, so a new release means a new `path`, which is reviewed like any other change.
- **Versions.** The version comes from the filename (`my-service-1.4.0.zip`), as for local files. `version` covers URLs without one; a version in the filename takes precedence.
- **Credentials stay on the server.** The credentials are only sent while redirects keep the scheme, host and port of the first URL. Once a redirect leaves it (for example to a CDN or object storage), they are not sent again. A `url` source never sends credentials, and URLs with credentials in them (`https://user:pass@...`) are refused.
- **Shared across files.** A named source can be declared in an included base file and used by the entries of every environment. A source in a later file replaces the source of the same name of an earlier one. An entry whose `from` names no source fails validation.
- **Dry runs.** With `--dry` nothing is downloaded, and the version is read from the filename. A file which returns HTTP 404 counts as missing, so `optional: true` skips the entry.
- **Masked.** The password is masked in the output, like all secrets.

#### Cloudsmith packages

thin-edge.io publishes its packages to public [Cloudsmith](https://cloudsmith.io) repositories. A `cloudsmith` source creates software versions from them, like a GitHub source does from release assets:

```yaml
software:
  # The latest tedge and tedge-agent release for apt and apk: versions without
  # a url, which the package manager installs from the device's repositories
  - source:
      cloudsmith:
        repo: https://broadcasts.cloudsmith.com/thinedge/tedge-release
        packages: [tedge, tedge-agent]
        formats: [deb, alpine]
        architectures: [arm64, aarch64]

  # The two newest development builds of tedge
  - source:
      cloudsmith:
        repo: thinedge/tedge-main
        packages: [tedge]
        formats: [deb]
        version: latest-2

  # Every community plugin whose name starts with tedge-dot-, linked to the
  # download URL of each architecture's package
  - source:
      cloudsmith:
        repo: thinedge/community
        packages: ["tedge-dot-*"]
        binary: link
```

| Field | Description |
|-------|-------------|
| `repo` | `owner/repository`, or the URL of the repository, such as its broadcast page `https://broadcasts.cloudsmith.com/thinedge/tedge-release` |
| `packages` | Package names or glob patterns (required) |
| `formats` | `deb`, `rpm`, `alpine` and/or `raw` (default: all of them) |
| `architectures` | Architectures as the package format names them, e.g. `arm64`/`amd64` for deb and `aarch64`/`x86_64` for rpm and alpine (default: all) |
| `version` | `latest` (default), `latest-N` for the newest N versions, `all`, or an exact version such as `2.1.0` |
| `binary` | What each software version references: `auto` (default), `none`, `link` or `upload`, see below |

- **Binaries.** `binary` sets what the software versions reference:

  | `binary` | Software version | Software items |
  |----------|------------------|----------------|
  | `none` | No url: the device's package manager installs the version from its configured repositories (e.g. `apt install tedge=2.1.0`), resolving dependencies and picking the architecture | One per package and type, for all architectures (`tedge [apt]`) |
  | `link` | The Cloudsmith download URL: the device downloads that file and installs it | One per architecture (`tedge [arm64/apt]`) |
  | `upload` | The package, downloaded and uploaded to Cumulocity | One per architecture |
  | `auto` (default) | `none` for `deb`, `rpm` and `alpine` packages, `link` for `raw` packages, which no package manager installs | |

  With `none`, devices need the Cloudsmith repository in their package manager configuration, which the thin-edge.io install script sets up. Use `link` or `upload` for devices without it.
- **Metadata instead of filenames.** The name, version and architecture come from the package metadata, so every package format works, including apk files whose names have no architecture. The software type follows the format: `deb` → `apt`, `rpm` → `rpm`, `alpine` → `apk`; `raw` packages get the type from the filename (e.g. `archive`). The entry's `type`, `namePrefix` and `version` override them as for other sources.
- **Versions as the package manager uses them.** The version is Cloudsmith's version of the package, e.g. `2.1.0` for deb, `2.1.0-1` for rpm (with the release) and `2.1.0-r0` for apk, so it can be passed to the package manager as it is.
- **Selected per package and format.** `latest` and `latest-N` select the newest versions of each package name and format (sorted by Cloudsmith), with every architecture of those versions (with `binary: none`, the `architectures` field only limits which packages are read). Repositories with development builds such as `tedge-main` publish many versions, so for exact package names the listing stops as soon as the selected versions are complete. A glob reads every package whose name starts with the part before the first wildcard.
- **Public repositories.** The packages are listed through the Cloudsmith API without credentials. Private repositories are not supported yet.

#### Monorepos with a release per component

Some repositories publish separate releases for each component, e.g. with [release-please](https://github.com/googleapis/release-please): [thin-edge/tedge-flows-examples](https://github.com/thin-edge/tedge-flows-examples/releases) has tags such as `c8y-deploy-poll-v0.6.1` and `c8y-deploy-status-v0.3.1`. `release: latest` would only find the newest release of the whole repository. `tags` limits the releases to tags matching glob patterns, and `release` then selects per pattern:

```yaml
software:
  # The latest release of each of the three flows
  - source:
      github:
        repo: thin-edge/tedge-flows-examples
        tags: ["c8y-deploy-poll-v*", "c8y-deploy-status-v*", "c8y-deploy-operation-v*"]
        release: latest   # or latest-N (per pattern) or all
        assets: ["*.tar.gz"]
        linkOnly: true
```

- **Per pattern.** `latest` gives the newest release of each pattern, `latest-N` the newest N of each, and `all` every matching release. A specific tag can't be combined with `tags`.
- **Per component.** A `{component}` placeholder groups the releases by the part of the tag it matches, and `release` then selects per component. `tags: ["{component}-v*"]` with `release: latest` gives the newest release of every component, including components added later, without listing them:

  ```yaml
  - type: flow
    source:
      github:
        repo: thin-edge/tedge-flows-examples
        tags: ["{component}-v*"]   # c8y-deploy-poll-v0.6.1: component c8y-deploy-poll
        release: latest            # per component
        assets: ["*.tar.gz"]
        linkOnly: true
  ```

  The component matches as much of the tag as possible, so `{component}-v*` splits a tag at its last `-v`. Text around it narrows the components, e.g. `c8y-{component}-v*` only matches tags starting with `c8y-`. With `{component}`, every page of the release list is read, since a component can appear on any page.
- **Version fallback.** The tag from the pattern's first wildcard on is the version, so `c8y-deploy-poll-v0.6.1` gives `0.6.1` with `c8y-deploy-poll-v*` or `{component}-v*` (used when the asset filename has no version).
- **Paging.** The releases are read page by page (newest first) until every pattern has its releases, so components with older releases also work in repositories with many releases.

#### Linking or uploading GitHub assets

Firmware images are often large, so firmware entries with a GitHub source **link** the release assets by default: the asset's download URL is stored in the firmware version's URL field, and nothing is downloaded or uploaded. Devices then download the image from GitHub, so this only works for public repositories.

Set `linkOnly: false` on a firmware entry to download the assets and upload them to Cumulocity instead, for example for private repositories or devices without access to GitHub:

```yaml
firmware:
  - name: tedge-rugix-pi
    deviceType: rugix-pi
    source:
      github:
        repo: thin-edge/tedge-rugix-image
        assets: ["*.img.xz"]
        linkOnly: false # upload the images to Cumulocity
```

Software and configuration entries upload by default. Set `linkOnly: true` on them to link instead.

Changing `linkOnly` on an entry which was already synced updates the existing versions on the next run, without `--replace`: a linked version is replaced with an uploaded binary, an uploaded one is switched to the link (and its old binary removed), and a link whose URL changed is updated. An already uploaded binary is not compared by content, so replacing it still needs `--replace`.

Any source can be marked `optional: true`: when the local path does not exist or nothing matches (no files, no release assets), the entry is reported as `skipped` instead of failing the run. This is useful when a build directory only exists on some pipelines.

With a GitHub source, `release: all` mirrors every release into the tenant, and `release: latest-5` keeps just the most recent five. Pointing a firmware entry at an image repository is enough to populate the firmware version history:

```yaml
firmware:
  - name: tedge-rugix-pi
    deviceType: rugix-pi
    source:
      github:
        repo: thin-edge/tedge-rugix-image
        release: latest-5
        assets: ["*.img.xz"]
```

### Version resolution

For each artifact the version is determined by (first match wins):

1. `version` set explicitly on the manifest entry
2. Version parsed from the filename (package conventions for software; build-system conventions or `versionPattern` for firmware)
3. The GitHub release tag (with a leading `v` stripped)

Firmware entries with non-standard naming can extract versions with a regex:

```yaml
firmware:
  - deviceType: model7
    versionPattern: 'BUILD(\d+)'   # single capture group = version
    source:
      path: ./firmware
      patterns: ["FW_MODEL7_*.custom"]
```

The firmware `deviceType` supports placeholders derived from each parsed artifact (`{name}`, `{version}` and `{filename}`), so the device type can follow the artifact naming without listing every image explicitly:

```yaml
firmware:
  - deviceType: "linux-{name}"   # e.g. linux-core-image-tedge-rpi4
    source:
      path: ./tmp/deploy/images
      patterns: ["*.wic.bz2"]
```

### Explicit entries

Instead of a `source`, a software, firmware or configuration entry can declare a single item explicitly. Nothing is parsed from filenames: the given values are used as-is.

#### Software

A software entry with `name` declares one software version with its `version`, and optionally `type` (softwareType), `url`, `description` and `deviceType`:

```yaml
software:
  # A package which devices install from their own package repositories:
  # the version has an empty url
  - name: tedge
    version: latest
    type: apt

  # A package hosted elsewhere
  - name: sensor-agent
    version: 2.1.0
    type: apt
    url: https://example.com/packages/sensor-agent_2.1.0_arm64.deb
```

- `version` is required and used as-is, so `latest` is a version called `latest` (for example meaning "install the latest version from the package repository").
- Without `url`, the version is created with an empty url and nothing is uploaded.
- `description` is the description of the software item. Without it, a new item gets a generated description, and an existing item keeps its own.
- `deviceType` restricts the software to a device type. Items with the same name and type but different device types are separate items.
- `description` and `deviceType` only apply to explicit entries.
- `name` and `source` are mutually exclusive, and `namePrefix` and `typeMap` only apply to entries with a source.

#### Firmware

A firmware entry without a `source` declares one firmware version with its `name`, `version`, an optional `url` and an optional `deviceType` (the `{name}` and `{version}` placeholders use the declared values). For entries with a source, `name` and `version` keep overriding the parsed values.

```yaml
firmware:
  - name: tedge-rugix-pi
    version: 20261104.2250
    deviceType: rugix-pi
    url: https://github.com/thin-edge/tedge-rugix-image/releases/download/20261104.2250/tedge-debian-12-rpi_20261104.2250.img.xz
```

- Without `url`, the version is created with an empty url and nothing is uploaded.
- Without `description`, a new firmware item gets a generated description. An existing item keeps its own, unless the run changes its `deviceType`.
- `versionPattern` only applies to entries with a source.

#### Configuration

A configuration entry without a `source` declares one configuration item with its `name` and `configurationType`, and either a `url` or inline `content`:

```yaml
configuration:
  # Inline content, uploaded as a file
  - name: mosquitto
    configurationType: mosquitto.conf
    deviceType: thin-edge.io
    filename: mosquitto.conf   # optional, defaults to the name
    content: |
      listener 1883
      allow_anonymous false

  # A file hosted elsewhere
  - name: collectd
    configurationType: collectd.conf
    url: https://example.com/config/collectd.conf
```

- Inline `content` is uploaded as a file called `filename` (defaults to the `name`). `${VAR}` references in the content are expanded, and the content can be [encrypted with SOPS](#secrets-with-sops) (e.g. `encrypted_regex: ^(content)$`), so configuration with secrets can be kept in git.
- `url` and `content` are mutually exclusive. With neither, the configuration item is created without a url.
- The file in the tenant is compared with the manifest on every run, for inline `content` and for entries with a source. The same content is reported as `unchanged`; other content is uploaded and reported as `updated`. The file is only downloaded for the comparison when its size matches.
  - **A file which was changed by hand in the tenant is overwritten** when it differs from the manifest. To keep such changes, copy them into the manifest first (see `--configuration-content` in [Exporting the repositories](#exporting-the-repositories)).
  - A file which no longer exists in the tenant is uploaded again. If the file can't be read for another reason, such as a missing permission, the entry fails and nothing is changed.
  - The former file stays in the inventory of the tenant after an update.
  - Only the content counts: a different `filename`, `description` or `deviceType` alone does not update an existing item.
  - Declare each combination of name and `configurationType` once. Two entries for the same item with different content overwrite each other on every run.
- An item with a `url` is updated when the `url` changes. The file behind the `url` is not compared.
- `replace: true` replaces the item and uploads its file again on every run, also when nothing changed (like `--replace`, but only for this entry). It is not needed to apply changed content. It also works for entries with a source. Such an entry is reported as `updated` on every run. The former name `force: true` is still read.

### Additive and exact lists

By default a sync only adds: what is in the tenant but not in the manifest is kept, so built-in objects can be extended and changes made by hand survive a run. Where a list can also remove what it doesn't name, it takes one of two forms:

```yaml
# A plain list: additive. Listed items are added or updated, others are kept
permissions: [ROLE_INVENTORY_READ, ROLE_ALARM_READ]

# An object with mode and items: the list is the complete set
permissions:
  mode: exact          # additive (default) | exact
  items: [ROLE_INVENTORY_READ, ROLE_ALARM_READ]
```

With `mode: exact`, removing an item from the manifest removes it from the tenant on the next run, and an empty (or missing) `items` removes everything. A plain list is the short form of `mode: additive`. The same two modes are used by:

| List | `mode: exact` removes | Never removed |
|------|-----------------------|---------------|
| `alarmMapping` | the mappings of alarm types which are not listed | |
| `globalRoles[].permissions` | the permissions of the global role which are not listed | not allowed for built-in global roles; refused for a global role of the user running the sync when it would remove a permission |
| `users[].globalRoles` | the user from the global roles which are not listed | refused for the user running the sync |
| `users[].inventoryRoles` | the user's inventory roles and assignments which are not listed | refused for the user running the sync |
| `applications[].extensions` | the installed extensions which are not listed | kept when a listed extension can't be resolved |
| `tenants[].applications` | the subscriptions of the tenant which are not listed | applications owned by the tenant itself, and the credentials application of the [targets](#target-tenants) section |
| `deploymentManager.deployments` | the deployments which are not listed, with all their versions | |
| `deploymentManager.deployments[].versions` | the versions of the deployment which are not listed | the active version |

`digitalTwin` has the same `mode` field on the section itself, limited to the definitions tagged `managedBy` (see [Digital Twin Manager definitions](#digital-twin-manager-definitions)).

- **Errors name the form**: an item is `globalRoles[0].permissions[1]` in a plain list and `globalRoles[0].permissions.items[1]` in the object.
- **`validate` warns** about an exact list without items, since it removes everything (all permissions of a role, all global roles or inventory roles of a user, all deployments).
- **Dry run**: `--dry` lists what would be removed, marked `not listed, mode exact`. Without an active session it says that unlisted items are removed.
- **Includes**: the items of all files are merged by key (the later file wins), and `mode` comes from the last file which sets one. A plain list sets no mode, so it adds items to a base file with `mode: exact` without switching exact mode off.
- **Exports** write plain lists (additive), so applying an export to the same tenant changes nothing.

### Tenant option lookups

Tenant option values can be resolved by reference instead of hardcoding them, using `valueFrom` with exactly one reference:

| `valueFrom` | Value |
|-------------|-------|
| `application` | The ID of the application with this name (looked up when applying) |
| `device` | The managed object ID of the device with this name (looked up when applying) |
| `env` | The value of an environment variable, see [Secret references](#secret-references) |
| `generate` | A generated value, see [Generated values](#generated-values) |

```yaml
tenantOptions:
  - category: application
    key: default.application
    valueFrom:
      application: devicemanagement
  - category: integration
    key: api.secret
    valueFrom:
      env: INTEGRATION_SECRET
```

### Alarm mapping

`alarmMapping` is the Alarm mapping page of the Administration application: it changes the severity and text of the alarms of a type, or drops them:

```yaml
alarmMapping:
  - type: c8y_NoisyAlarm
    severity: NONE                 # drop these alarms
  - type: c8y_TemperatureAlarm
    severity: MAJOR                # keep the alarm text
  - type: c8y_UnavailabilityAlarm
    severity: MINOR
    description: Device not reachable
```

| Field | Description |
|-------|-------------|
| `type` | Required. The alarm type to map. Each type can be listed once |
| `severity` | Required. `CRITICAL`, `MAJOR`, `MINOR`, `WARNING`, or `NONE` to drop the alarm, in any case (`minor` is `MINOR`). `validate` and the JSON schema reject other values |
| `description` | The new alarm text. Leave it out to keep the text of the alarm |
| `state` | `present` (the default) creates or updates the mapping. `absent` deletes the mapping of the type if it exists. An absent entry may keep its `severity` and `description` (they are ignored), so switching between the two states is a one-line change |

- **Storage**: Cumulocity stores the mapping as tenant options of the `alarm.type.mapping` category, one option per alarm type with the value `SEVERITY|description` (`GET /tenant/options/alarm.type.mapping` returns them as one object). The section translates between that string and the fields: it reads the category once, compares by field (so `MAJOR` and `MAJOR|` in the tenant are the same mapping), and writes all changed alarm types with one request.
- **Additive (default)**: alarm types in the tenant which the manifest doesn't list keep their mapping. Only entries with `state: absent` are deleted, one request each:

  ```yaml
  alarmMapping:
    - type: c8y_LegacyAlarm
      state: absent        # alarms of this type keep their own severity and text again
  ```
- **Exact**: to make the manifest the complete alarm mapping, write the section as an object with `mode: exact` and the list under `items` (see [Additive and exact lists](#additive-and-exact-lists)). The mappings of alarm types which are not listed are deleted too, including mappings added in the UI (Cumulocity can't tell which options a manifest created). `mode: exact` without `items` deletes the whole alarm mapping. A plain list is the short form of `mode: additive`.

  ```yaml
  alarmMapping:
    mode: exact            # additive (default) | exact
    items:
      - type: c8y_NoisyAlarm
        severity: NONE
  ```

  With exact mode, `tenantOptions` can't set options of the `alarm.type.mapping` category, since the section would delete them.
- **Includes**: the mappings of all files are merged by `type` (the later file wins). `mode` comes from the last file which sets it; a file with the plain list sets no mode, so it adds mappings to a base file with `mode: exact` without switching exact mode off.
- **Not in `tenantOptions`**: `export` writes the mapping in this section as a plain list (additive), sorted by type, and leaves the `alarm.type.mapping` category out of `tenantOptions`. Setting the same alarm type in both sections is a validation error.
- **`--dry` shows the change**: a dry run reads the mapping of the tenant and lists each alarm type to create, the fields to update with their old and new values, and the mappings to delete with their current value (in exact mode also `not in the manifest`). Without an active session, it lists the desired mapping without comparing it, and in exact mode one line saying that unlisted mappings are deleted.

### Retention rules

Retention rules have no name, so a rule is identified by its selector combination: `dataType` plus the optional `fragmentType`, `type` and `source` filters (defaulting to the `*` wildcard). The rules in the tenant are matched against that combination: a missing rule is created, and an existing rule is updated when its `maximumAge` (or `editable`, when set) differs. Rules in the tenant that are absent from the manifest are left alone (no prune mode yet).

```yaml
retentionRules:
  - dataType: MEASUREMENT # ALARM | AUDIT | BULK_OPERATION | EVENT | MEASUREMENT | OPERATION | *
    maximumAge: 365       # days
  - dataType: EVENT
    type: c8y_LocationUpdate
    maximumAge: 30
```

> **Note**: updating a rule that is marked non-editable in the tenant fails. Such system rules must be unlocked or removed manually first.

### Cumulocity certificate authority

The `certificateAuthority` section enables or disables the tenant's Cumulocity certificate authority (CA), which issues device certificates (for example for certificate-based device registration):

```yaml
certificateAuthority:
  enabled: true                 # required
  autoRegistrationEnabled: true # optional; left untouched when omitted
```

- `enabled: true` creates the CA when the tenant does not have one yet, and sets its trusted certificate to `ENABLED`.
- `enabled: false` sets the CA's trusted certificate to `DISABLED`. The CA is never deleted, since deleting it would invalidate every certificate it issued. If the tenant has no CA, nothing happens.

Creating the CA requires the certificate authority feature to be available on the tenant.

### Trusted certificates and revocation lists

The `trustedCertificates` section uploads device CA certificates into the tenant trust store (Device Management → Management → Trusted certificates). Sources may be PEM files (each `CERTIFICATE` block in a file is synced, so chain files work; other blocks such as private keys are ignored) or single DER/base64-encoded certificates; directories are scanned for `*.pem`, `*.crt` and `*.cer` by default. Certificates are matched by their SHA-1 fingerprint: missing ones are uploaded, and the `name`, `status` and `autoRegistrationEnabled` of existing ones are updated when they differ. Certificates are never deleted.

```yaml
trustedCertificates:
  - autoRegistrationEnabled: true # only managed when set
    source:
      path: ./certificates # scans for *.pem, *.crt, *.cer by default

  # a single certificate with an explicit name, kept uploaded but disabled
  - name: legacy-factory-ca
    status: DISABLED # ENABLED (default) | DISABLED
    source:
      path: ./certificates/archive/legacy-factory-ca.pem
```

The certificate name defaults to the certificate's subject common name, then the filename. `status` defaults to `ENABLED` and is always managed; `autoRegistrationEnabled` is only managed when set in the manifest.

The `certificateRevocationLists` section uploads certificate revocation entries from CSV files (header `SERIALNO[,DATE]`, one certificate serial number in hex per row, the revocation date is optional). Files are validated locally before uploading. Uploads are **additive**: entries already on the tenant revocation list are never removed.

```yaml
certificateRevocationLists:
  - source:
      path: ./certificates/revoked.csv
```

```csv
SERIALNO,DATE
3f9a1c84d2,2026-01-15T00:00:00Z
0b77e2
```

Since the file content must be read, `url` sources are not supported for these sections (GitHub release assets work, since they are downloaded first).

### Microservices, web applications and extensions

Applications are split into three sections, like the Ecosystem pages of the Administration application:

| Section | Administration page | What it does |
|---------|--------------------|--------------|
| `microservices` | Microservices | Subscribes microservices to the target tenant; with a `source`, creates the microservice and uploads its binary |
| `extensions` | Extensions | Uploads UI extensions (plugin packages) into the tenant running the sync |
| `applications` | Applications | Subscribes web applications to the target tenant; with a `source`, keeps a tenant-owned copy at the version of the source; installs `extensions` into the application |

The sections run in this order, so a web application can install an extension uploaded in the same run.

> **Migrating from the combined `applications` section:** move the microservices (entries with `type: MICROSERVICE`, and entries without `type` which name a microservice) to `microservices`, and remove `type: HOSTED` from the web application entries which stay in `applications`. An entry with `type` in `applications` fails validation with a message which says what to change.

#### Subscriptions

An entry normally just subscribes an existing microservice or web application to the target tenant. `subscribed: false` declares the opposite: the application is unsubscribed. A missing application or subscription counts as the desired state, so the entry stays idempotent:

```yaml
microservices:
  - name: advanced-software-mgmt
  - name: cloud-remote-access
    subscribed: false

applications:
  - name: cockpit
```

The current subscriptions of the target tenant are read first (for the current tenant with the same request as `c8y currenttenant listApplications`), so applications which are already subscribed (or already unsubscribed) are reported as `unchanged` without calling the (un)subscribe API. A `microservices` entry only matches a subscribed microservice.

Subscriptions to applications which the tenant does not own, such as the built-in microservices owned by the `management` tenant, can generally only be changed by the owner tenant. When an (un)subscribe request is denied (`403`) and the application is owned by a tenant which is neither the target tenant nor the tenant running the sync, the entry is reported as `skipped` with the owner tenant, instead of failing the run:

```
  ⏭ [microservices] smartrule (skipped): subscribe denied: the application is owned by tenant management; subscribe it from tenant management (e.g. with a targets section selecting t12345)
```

To change such subscriptions, run `c8y tenant-sync` from the owner tenant with a [targets section](#target-tenants) selecting the tenants to maintain. A denied request for an application which the target tenant or the running tenant owns is still a failure, since it points to missing permissions.

#### Subscribing microservices only to selected targets

With `subscribed: auto`, one manifest can upload a microservice into a parent tenant (such as the `management` tenant) and subscribe it only to the tenants which are selected as targets:

```yaml
microservices:
  - name: my-microservice
    subscribed: auto
    source:
      path: ./build/my-microservice.zip
```

```bash
c8y tenant-sync run tenant.yaml                  # in a parent tenant: only uploads the microservice
c8y tenant-sync run tenant.yaml --target t12345  # uploads it when needed, and subscribes t12345
```

- Every tenant which the targets select (with a target flag or the [`targets` section](#target-tenants)) is subscribed, also a parent tenant when it is selected itself, for example with its own ID in `--target` or with `targets.current: true`.
- Without a selection, the target is the tenant of the session. It is subscribed, except when it can have subtenants (`allowCreateTenants` in `c8y currenttenant get`, and always for the `management` tenant), even if it has none yet: the subscription is then reported as `skipped`.
- `auto` never unsubscribes: a parent tenant which is already subscribed stays subscribed.
- Without a `source`, the same rules apply to the subscription, and nothing is uploaded.
- A binary uploaded without a subscription is not [waited for](#waiting-until-a-microservice-is-ready).
- `--dry` reads whether the tenant of the session can have subtenants, so it shows whether the tenant would be subscribed.
- Only `microservices` accept `auto`, not `applications`.

#### Microservices from a source

With a `source`, the microservice is also created when missing (`contextPath` defaults to the name, `key` to `<name>-application-key`) and its binary (a single zip) uploaded. The source is listed without downloading first, and the binary is uploaded when:

- the microservice is new, or has no binary yet (for example after a failed upload),
- the source version differs from the `manifest.version` of the microservice. The version comes from the filename (`my-microservice-1.2.0.zip`), the GitHub release tag or the `version` of an [http source](#http-sources), so a scheduled run picks up new releases,
- or `--replace` is given. Without a version in the source, an existing binary is only replaced with `--replace`.

The source is downloaded before the microservice is created, so a failed download does not leave a microservice without a binary behind.

Hosting your own microservices requires the tenant running the sync to be subscribed to the `feature-microservice-hosting` application, which its parent tenant (or your Cumulocity provider) controls. The `management` tenant doesn't need it. The subscription is not checked beforehand: when the platform refuses the upload (403), the entry fails with a hint about the subscription and the required role. A microservice which was created for the refused upload stays without a binary, and the next run retries the upload. A parent tenant can enable hosting for its child tenants with tenant-sync, for example with `tenants[].applications: [feature-microservice-hosting]`.

```yaml
microservices:
  - name: my-microservice
    source:
      path: ./build/my-microservice.zip
```

#### Manifest overrides

A build ships one `cumulocity.json`, so every environment would get the same size, scaling and roles. `manifest` overrides fields of the shipped manifest: the overrides are written into a copy of the downloaded zip before the upload, so each environment can set its own values without a new build. The other files of the zip (such as the image) are copied as they are.

```yaml
microservices:
  - name: my-service
    source:
      github: {repo: acme/my-service, assets: ["my-service-*.zip"]}
    manifest:
      requestedResources: {cpu: 500m, memory: 2Gi}
      resources: {cpu: "2", memory: 4Gi}
      replicas: 2
      scale: NONE
      appendRequiredRoles: [ROLE_SMS_ADMIN]
      livenessProbe: {initialDelaySeconds: 300}
```

| Field | What it does |
|-------|--------------|
| `resources`, `requestedResources` | `cpu` and `memory` as Kubernetes quantities above zero (`500m`, `2`, `4Gi`), as a string or a number. Each value set replaces the shipped one; the others stay as shipped |
| `replicas` | The number of instances, 1 or more |
| `scale` | `NONE` or `AUTO` |
| `appendRequiredRoles` | Roles (`ROLE_...`) added to the shipped `requiredRoles`, without duplicates. Roles are only added, never removed |
| `livenessProbe`, `readinessProbe` | Timings merged into the shipped probe: `initialDelaySeconds` (0 or more), `periodSeconds`, `timeoutSeconds`, `failureThreshold` and, for `readinessProbe` only, `successThreshold` (1 or more). The check (`httpGet`, `exec` or `tcpSocket`) stays as shipped, so the shipped manifest must define the probe |
| `description` | The description of the microservice |

The other fields of the manifest, such as `version` and `isolation`, can't be overridden. A request above its limit is rejected, also when only the limit is lowered below the shipped request.

With `manifest`, the version alone no longer decides. When the microservice already runs the source version, the source is downloaded and the stored manifest of the microservice is compared with the shipped manifest plus the overrides (the fields in the table above, with `requiredRoles` compared as a set). When they differ, the zip is uploaded again at the same version, so a size change needs no new release:

```
  ↻ [microservices] my-service (updated): manifest: resources, replicas differs (re-uploaded my-service-1.4.0.zip with manifest overrides)
```

Since the comparison includes the shipped manifest, removing an override reverts it on the next run: the shipped value is uploaded again. An empty `manifest: {}` reverts every override. Removing the whole `manifest` field turns the comparison off (the version decides again, and the source is no longer downloaded when the version matches), so set `manifest: {}` until the overridden microservice has been uploaded again. `--dry` plans the entry without downloading anything.

Per-environment values come from [`include`](#composing-manifests): a base manifest declares the microservice and its source, and each environment's file adds `manifest`. Entries of the same microservice are merged field by field, so the environment file only lists what it changes:

```yaml
# base.yaml
microservices:
  - name: my-service
    source:
      github: {repo: acme/my-service, assets: ["my-service-*.zip"]}

# prod.yaml
include: [base.yaml]
microservices:
  - name: my-service
    manifest:
      resources: {cpu: "4", memory: 8Gi}
      replicas: 3
```

#### Several variants of one microservice

One zip can be deployed as several microservices, for example a small and a large variant of the same engine. Each variant is its own entry with the same `source` and its own `name` and `manifest`:

```yaml
microservices:
  - name: my-engine-small
    source:
      github: {repo: acme/my-engine, assets: ["my-engine-*.zip"]}
    manifest:
      resources: {cpu: "1", memory: 1Gi}

  - name: my-engine-large
    contextPath: my-engine-large
    source:
      github: {repo: acme/my-engine, assets: ["my-engine-*.zip"]}
    manifest:
      resources: {cpu: "4", memory: 8Gi}
      replicas: 2
```

A file is downloaded once per run, so the variants share one download of the zip (also when the manifest is applied to several target tenants). Each variant is compared, created and uploaded on its own, with its own manifest overrides.

The variants share the context path of the shipped `cumulocity.json` unless an entry sets its own `contextPath`. The `contextPath` of an entry is used when the microservice is created, and replaces a different `contextPath` declared in the shipped manifest of the uploaded zip:

```
  ✚ [microservices] my-engine-large (created): created and uploaded my-engine-1.4.0.zip with context path my-engine-large
```

Two subscribed microservices can't share a context path, so validation rejects subscribed variants (entries with the same `source`) when more than one of them leaves `contextPath` out, and two subscribed microservices with the same `contextPath`:

```
invalid manifest:
  - microservices "my-engine-small", "my-engine-large": variants of the same source share the context path of the shipped manifest; set a different contextPath on all but one of them
```

#### Keeping old microservice binaries

Each upload adds a binary to the microservice, and the platform keeps every one of them. `keepBinaries` limits how many are kept, as for [web applications](#web-applications-from-releases-cloning-built-in-applications):

```yaml
microservices:
  - name: my-service
    source:
      github: {repo: acme/my-service, assets: ["my-service-*.zip"]}
    keepBinaries: 3                # keep the active version and the two before it
```

- With `keepBinaries: N`, the oldest binaries (by creation time) beyond N are deleted after each upload. The active binary, which after an upload is the uploaded one, is never deleted. Without it all binaries are kept.
- The cleanup also runs when the version is already active, so lowering N or binaries left over from earlier deployments are cleaned up on the next run:

```
  ↻ [microservices] my-service (updated): version 1.4.0 already active; deleted 2 old binaries
```

- Keep at least 2 to be able to go back to the previous binary. A failed deletion fails the entry, but the other binaries are still deleted and the microservice is still subscribed.
- `keepBinaries` requires a `source` (possibly from another file, see [`include`](#composing-manifests)). `--dry` reports the limit in the planned entry, without listing the binaries.

#### Waiting until a microservice is ready

An upload is done when the request succeeds, but the microservice can take minutes to pull its image and start, and can fail its probes after that. With `wait`, the run checks that an uploaded binary starts:

```yaml
microservices:
  - name: my-service
    source:
      github: {repo: acme/my-service, assets: ["my-service-*.zip"]}
    wait:
      mode: deferred               # or: blocking, none (default)
      timeout: 5m                  # fail the entry when it isn't ready by then (default 5m)
      onFailure: rollback          # or: fail (default)
```

| `wait.mode` | Behavior | Use it when |
|-------------|----------|-------------|
| `none` (default) | The entry is done when the upload succeeds | Readiness doesn't matter to the run |
| `deferred` | The run carries on with the other entries and sections. The deferred microservices are checked together, after the last section (of the last target tenant), and an entry which isn't ready by its timeout fails then | Most deployments: the waits overlap with the rest of the run and with each other |
| `blocking` | The section waits for this microservice before the next entry | Something later in the run needs it: a web application or extension which calls it, a `commands` step, or another microservice which depends on it |

- A microservice is ready when its active binary is the uploaded one and each of its status objects (type `c8y_Application_<id>`, what the Status tab of the microservice in the Administration application shows) reports `Up`, with as many active instances as desired, no instances beyond those (an update still running the previous instances), and a status written after the upload. The status is checked every 5 seconds, from the tenant running the sync.
- The outcome is added to the result of the upload:

```
  ↻ [microservices] my-service (updated): version 1.3.2 -> 1.4.0 (uploaded my-service-1.4.0.zip); ready (2/2 instances ready)
  ✗ [microservices] my-service (failed): version 1.3.2 -> 1.4.0 (uploaded my-service-1.4.0.zip); rolled back to 1.3.2: version 1.4.0 not ready after 5m (0/2 instances ready, status Unavailable)
```

- Only a binary uploaded in this run is waited for, once it is subscribed: a microservice whose version is already active is not checked. With `--dry` nothing is uploaded, so nothing is waited for; the planned entry mentions the wait.
- `--wait none|deferred|blocking` sets the mode for the entries without `wait.mode`, so the manifest can stay the same between a quick dev run and a careful production run. `wait` requires a `source`, and an [`include`](#composing-manifests)d file can set some of its fields and leave the others to the base file.

**Rollback.** `onFailure: rollback` makes the previously active binary active again when the new one doesn't become ready in time. The entry is still reported as failed, with the version it went back to.

- It needs the previous binary to be kept: `keepBinaries` (see [above](#keeping-old-microservice-binaries)) of 2 or more, or unset. `c8y tenant-sync validate` warns about `onFailure: rollback` with `keepBinaries: 1`.
- A microservice which was new in this run has nothing to go back to: it stays in place, failed (`nothing to roll back to (no previous binary)`).
- [Manifest overrides](#manifest-overrides) are part of the uploaded binary's manifest, so a rollback also restores the previous size and roles.
- The rolled back microservice is not waited for again: its previous binary was known to run, and a second wait would make a failed run even slower.
- Web applications have no readiness to check, so `wait` applies to microservices only.

#### Web applications from releases (cloning built-in applications)

An `applications` entry with a `source` keeps a web application, owned by the tenant running the sync, at the version of its source. This is how a tenant clones a built-in application such as Device Management and keeps the clone up to date with the releases published at [Cumulocity-IoT/devicemanagement](https://github.com/Cumulocity-IoT/devicemanagement/releases):

```yaml
applications:
  - name: devicemanagement
    source:
      github:
        repo: Cumulocity-IoT/devicemanagement
        tags: ["v1025.*"]          # stay on the 1025 release line
        includePrereleases: true   # the releases are published as prereleases
        assets: ["devicemanagement-*.zip"]
    keepBinaries: 3                # keep the active version and the two before it
```

On each run:

- Only an application owned by the tenant running the sync counts as existing. The built-in `devicemanagement` application owned by the `management` tenant is left alone, and a tenant-owned copy with the same name and context path is created. That copy then replaces the subscribed application for the tenant. Its key defaults to `<tenant>-<name>-application-key`, since the built-in application already uses `<name>-application-key`; set `key` to choose another. An explicit `key` is kept in sync on every run (see [renaming web applications](#renaming-web-applications-and-changing-keys)). Like any manifest value it can use environment variables, for example `key: ${C8Y_TENANT}-dm-key` (c8y passes `C8Y_TENANT` to the extension; set it yourself when running the binary directly, otherwise the reference is left as written).
- The copy inherits the `description` of the application it replaces. The inherited description is set when the copy is created, or filled in when the copy has none, but never overwrites a description changed afterwards (for example in the UI). Set `description` in the entry to use your own; an explicit description is kept in sync on every run.
- The release is listed without downloading it and its version (from the asset filename such as `devicemanagement-1025.15.3.zip`, otherwise the release tag) is compared with the `manifest.version` of the application. The archive is only downloaded and uploaded when the versions differ, so a scheduled run picks up new releases without `--replace`:

  ```
    ↻ [applications] devicemanagement (updated): version 1025.14.0 -> 1025.15.3 (uploaded devicemanagement-1025.15.3.zip)
  ```

- The uploaded archive is activated (`activeVersionId`) and the tenant is subscribed to its copy; a subscription to the built-in application of the same name does not count.
- With `keepBinaries: N`, the oldest binaries (application versions) beyond N are deleted after each upload; the active binary and the one just uploaded are never deleted. Without it all binaries are kept, so every release adds another archive to the application. The cleanup also runs when the version is already active, so lowering N or binaries left over from earlier deployments are cleaned up on the next run.
- `--replace` re-uploads the archive even when the version is already active. When no version can be read from the source, an existing application is only re-uploaded with `--replace`.

Uploading a new archive replaces the application binary only. The extensions installed into the application (through the Administration application or the `extensions` of the entry) are stored in the application `config` and are kept.

The source must resolve to exactly one zip file; narrow it down with `github.assets` and `github.tags` (the repository publishes several release lines, such as `v1023.*` and `v1025.*`). By default (`owner: current`) the copy is owned by the tenant running the sync, so with a [targets section](#target-tenants) it is created once in that tenant and only the subscription is applied to the target tenants.

Set `owner: target` to give each target tenant its own copy instead. The copy is then created, upgraded and subscribed inside each target tenant, with the credentials of the target, and the `extensions` of the entry are installed into each copy. Each target can then change its copy (for example install more plugins in the Administration application) without affecting the other targets:

```yaml
targets:
  tenants: [t12345]

applications:
  - name: devicemanagement
    owner: target                  # a copy in each target tenant
    source:
      github:
        repo: Cumulocity-IoT/devicemanagement
        tags: ["v1025.*"]
        includePrereleases: true
        assets: ["devicemanagement-*.zip"]
    keepBinaries: 3
    extensions:                    # e.g. shared by the management tenant
      - deployment-manager-ui
      - deployment-strategy-ui
```

The `management` tenant owns the built-in applications which every tenant uses. An entry which would upload a binary into, or install extensions into, a web application owned by `management` fails instead, and suggests `owner: target`:

```
  ✗ [applications] devicemanagement (failed): the web application "devicemanagement" would be owned by the management tenant, which owns the built-in applications used by every tenant of the platform: set owner: target to give each target tenant its own copy instead
```

#### Cloning the application of the parent tenant

Instead of pulling a web application from GitHub, `source.parent` copies the application of the same name which the owner tenant uses but does not own: the one its parent tenant (or the `management` tenant) provides. The copy then follows whatever version the parent tenant runs, without tracking releases yourself:

```yaml
applications:
  - name: devicemanagement
    owner: target                  # a copy in each target tenant
    source:
      parent: {}                   # or parent: {name: devicemanagement}
    keepBinaries: 3
    extensions:
      - deployment-manager-ui
      - deployment-strategy-ui
```

On each run the `manifest.version` of the parent's application is compared with the version of the tenant-owned copy. Nothing is copied while they match. When the copy is missing or its version differs (or with `--replace`), the tenant clones the parent's application (Cumulocity names the clone `clone<name>`), downloads the active binary of the clone, deletes the clone again and uploads the binary to its own copy. A tenant can't download the binary of an application it does not own, which is why the temporary clone is needed. Everything else works as for a release source: the copy keeps the name and context path, inherits the description, rotates its binaries with `keepBinaries` and keeps its extensions.

```
  ↻ [applications] devicemanagement (updated): version 1025.14.0 -> 1025.15.8 (uploaded devicemanagement-1025.15.8.zip); copied from the application of tenant management
```

- The owner tenant must be subscribed to (or otherwise see) the parent's application, and the user needs `ROLE_APPLICATION_MANAGEMENT_ADMIN` to clone it.
- Set `parent.name` to copy an application of another name.
- If a run can't delete the temporary clone, the entry fails with its name and ID. Delete the leftover `clone<name>` application before the next run, since it can block the next clone.
- `validate --check-sources` doesn't check a parent source, since it is read from the tenant during the sync.

#### Renaming web applications and changing keys

A web application is identified by its name. To rename one without creating a second application, list its previous names in `renamedFrom`:

```yaml
applications:
  - name: acme-portal
    renamedFrom: [portal]          # previous names, tried in order
    contextPath: acme-portal       # optional: also move it to a new context path
    source:
      github:
        repo: acme/portal
        assets: ["acme-portal-*.zip"]
```

On each run:

- When the tenant which owns the copy has no web application named `name` but exactly one named in `renamedFrom`, that application is renamed in place. It keeps its ID, binaries, installed extensions and subscriptions, and the rest of the entry (version, description, `keepBinaries`, extensions) is applied to it as usual:

  ```
    ↻ [applications] acme-portal (updated): renamed from "portal"; context path "portal" -> "acme-portal"; version 1.4.0 already active
  ```

- Without `contextPath`, the application keeps its context path, so its URL stays the same. Set `contextPath` to move it to a new URL together with the new name.
- When applications with both the name and a previous name exist, or with several previous names, the entry fails as ambiguous and nothing is changed. Delete the application which is no longer needed (for example one created again under the old name), or remove `renamedFrom` to keep both.
- Only applications owned by that tenant are renamed (the tenant running the sync, or each target tenant with `owner: target`), never an application of another tenant with a previous name.
- Once no application has a previous name, `renamedFrom` has no effect and can be removed.

An explicit `key` or `contextPath` is also kept in sync on every run: when the existing application has another key or context path, it is updated (in the same request as a rename), and the result shows the change, for example `key "portal-application-key" -> "acme-portal-key"`. An entry which leaves `key` or `contextPath` out never changes them. The platform rejects a key or context path which another application already uses, and the entry fails with its error. `renamedFrom` and syncing the key and context path apply to web applications with a `source`; the `key` and `contextPath` of a microservice are still only used when it is created.

Validation rejects a previous name which is empty, equal to `name`, listed twice, declared as an application of its own, or a previous name of two entries.

#### UI extensions

The `extensions` section uploads UI extensions (plugin packages) into the tenant running the sync. The extension is created when missing, and a version is uploaded only when it is not on the extension yet:

```yaml
extensions:
  - name: my-widget-plugin
    source:
      github:
        repo: acme/my-widget-plugin
        assets: ["my-widget-plugin-*.zip"]
    tags: [latest, stable]    # carried by the version of the source (default: [latest])
    webSdkStableTag: true     # also tag it with e.g. 1018-stable (default: false)
    availability: SHARED      # PRIVATE, SHARED or MARKET (default: left as it is)
```

- The version is read from the archive filename (`my-widget-plugin-1.2.0.zip`) or the release tag without downloading. When the version is already on the extension, nothing is downloaded. Otherwise the archive is downloaded and the version in its `cumulocity.json` is used.
- The `name` must match the name in the `cumulocity.json` of the archive (ignoring case). The key and context path of a new extension are also taken from it. `validate --check-sources` downloads the archive and reports a wrong name with the right one:

  ```
    ✗ extensions[0]: cloud-http-proxy-ui.zip contains the extension "Cloud HTTP proxy", not "cloud-http-proxy-ui": set name to "Cloud HTTP proxy"
    ✓ extensions[0]: Cloud HTTP proxy 2.13.1 (context path sag-pkg-remote-access-cloud-http-proxy)
  ```
- `tags` are the tags which the version of the source carries, on every run. A tag on another version is moved to it, so rolling tags such as `stable` follow each new release, and a skipped upload still ends with the expected tags (see [Rolling tags and rollbacks](#rolling-tags-and-rollbacks)). Tags which are not listed are left as they are, and an empty list (`tags: []`) manages no tags.
- `webSdkStableTag: true` adds the tag `<major>-stable`, taken from the `webSdkVersion` in the `cumulocity.json` of the version (`1018.0.42` gives `1018-stable`). It moves like the other tags. Each major version has its own tag, so `1018-stable` stays on the newest 1018 version when a 1020 version is uploaded. An entry with `webSdkStableTag` fails when the `cumulocity.json` has no `webSdkVersion`.
- The version holding the `latest` tag is the active version of the extension, as when you upload it in the Administration application. A version which gets the `latest` tag, by an upload or a tag move, is activated. An extension without an active version gets its `latest` version activated on the next run.
- Versions are never deleted, and `--replace` does not upload a version which is already on the extension.
- `availability` decides who can see and install the extension, as on the extension's page in the Administration application: `PRIVATE` for the tenant running the sync only, `SHARED` for its subtenants too, and `MARKET` for every tenant. It is set when the extension is created and kept in sync on every run, also when the version is already uploaded:

  ```
    ↻ [extensions] my-widget-plugin (updated): version 1.2.0 already uploaded; availability PRIVATE -> SHARED
  ```

  Without `availability`, a new extension gets the platform default (`PRIVATE`) and the availability of an existing one is left as it is, so a change made in the Administration application is kept.

Install extensions into a web application with its `extensions` list. Each entry is `<name>[@<version or tag>]` (default: `latest`), or an object with `name`, `version` and `installed`:

```yaml
applications:
  - name: devicemanagement
    source:
      github:
        repo: Cumulocity-IoT/devicemanagement
        tags: ["v1025.*"]
        includePrereleases: true
        assets: ["devicemanagement-*.zip"]
    extensions:
      - my-widget-plugin            # latest version
      - other-plugin@1.2.0          # a version or a tag
      - name: old-plugin
        installed: false            # removed from the application
```

- This is the manifest version of opening the application in the Administration application and selecting the extension under **Plugins > Install plugin**. Both write the extension into the application's `config.remotes` as `"<contextPath>@<version>": [<modules>]`. The modules are the `exports` of the `cumulocity.json` of that version. The application loads the extension the next time it is opened.
- An entry references the extension by its name or its context path, ignoring case.
- Installing is additive: extensions installed through the Administration application which are not listed are kept. `installed: false` removes one. To make the list the complete set, use `{mode: exact, items: [...]}` (see [Additive and exact lists](#additive-and-exact-lists)): installed extensions which are not listed are removed, shown as `devicemanagement/<context path>` with `removed version 1.0.0 (not listed, mode exact)`. When a listed extension can't be resolved, nothing unlisted is removed, since it could be that extension.
- Names are easy to get wrong, so they are checked twice:
  - `validate` warns about an entry which is not uploaded by the `extensions` section, and suggests the closest declared names. It is only a warning, since the extension may already be on the tenant (for example a shared one). With `--check-sources` the context paths and names in the archives count too.

    ```
      ⚠ applications[0].extensions[0]: "Cloud HTTP Proxi" is not uploaded by the extensions section, so it must already be on the tenant (matched by name or context path); did you mean "Cloud HTTP proxy"?
    ```

  - At run time, an extension which the tenant can't install fails with the closest names and context paths of the extensions on the tenant:

    ```
      ✗ [applications] devicemanagement/Cloud HTTP Proxi (failed): extension "Cloud HTTP Proxi" not found; did you mean "Cloud HTTP proxy"?
    ```

- The `extensions` section runs before `applications`, so an extension uploaded in a run can be installed in the same run. With `--only applications`, the extension must already be on the tenant.
- An extension is only changed when the version (or the version the tag points to) or its modules differ from the installed ones, so `latest` follows new uploads on the next run:

  ```
    ↻ [applications] devicemanagement/my-widget-plugin (updated): version 1.0.0 -> 1.2.0
  ```

- The extensions are stored in the application `config`, which only the owner of the application can change. The application must therefore be owned by the tenant running the sync: give a built-in application such as `devicemanagement` a `source` to replace it with a tenant-owned copy. Without a source, the entry fails when the tenant owns no web application of that name.
- The extensions are installed once per run in the tenant running the sync, also with a [targets section](#target-tenants). With `owner: target` they are installed into the copy of each target tenant instead.

#### Rolling tags and rollbacks

A web application installs an extension at a version or at a tag, such as `my-widget-plugin@stable`. The tag is resolved on every run, so moving a tag changes what every application installed at that tag loads after the next run. The `tags` of an `extensions` entry decide where the tags are: the version of the source carries them on every run.

- When a new version is uploaded, it gets the tags, and they are taken off the previous version.
- When the version is already on the extension, the upload is skipped, but the tags are still moved to it. A tag moved by hand in the Administration application is moved back on the next run.
- A tag other than `latest` is taken off the other version before it is added, so no two versions hold it. `latest` is added first and only then taken off the other version, so the extension always has a `latest` version.

```
  ↻ [extensions] my-widget-plugin (updated): version 1.1.0 already uploaded; tags latest, stable added; tags latest, stable removed from 1.2.0; activated version 1.1.0
```

To roll back a bad release, pin the source to the last good release. The next run moves the tags back to it. Nothing is downloaded, since that version is still on the extension:

```yaml
extensions:
  - name: my-widget-plugin
    source:
      github:
        repo: acme/my-widget-plugin
        release: v1.1.0          # was: latest
        assets: ["my-widget-plugin-*.zip"]
    tags: [latest, stable]
```

Every application installed at `latest` or `stable` then goes back to 1.1.0, in every tenant which uses the extension when it is shared. The rollback is an ordinary commit, which is reviewed and reverted like any other change. Remove the pin once the fix is released, and the tags move forward to the new version.

The source must still resolve the old release. A pin to a deleted release, or to a version an HTTP source no longer serves, fails like any other source which can't be resolved.

### Device groups

The `deviceGroups` section creates a tree of device groups, so every tenant has the same structure (regions, sites, production lines, customers) and dashboards, inventory roles and bulk operations can target the groups consistently.

```yaml
deviceGroups:
  - name: Europe
    description: European sites
    fragments:                 # optional: extra fragments merged into the managed object
      customer_Region:
        code: EU
    groups:
      - name: Plant Berlin
        groups:
          - name: Line 1
          - name: Line 2
  - name: Asia
    groups:
      - name: Line 1           # names only need to be unique within the parent
```

```
  ✚ [deviceGroups] Europe (created)
  ✚ [deviceGroups] Europe/Plant Berlin (created): linked to Europe
  ✓ [deviceGroups] Europe/Plant Berlin/Line 1 (unchanged)
  ↻ [deviceGroups] Europe/Plant Berlin/Line 2 (updated): linked to Europe/Plant Berlin
```

- A device group is a managed object with the `c8y_IsDeviceGroup` fragment. Root groups are created with the type `c8y_DeviceGroup`, nested groups with `c8y_DeviceSubgroup`, and new groups get the [`c8y_TenantSync`](#identifying-synced-items) fragment.
- A group is identified by its **name within its parent**: a root group by name among the device groups without a parent, a nested group by name among the device groups linked to its parent as a child asset. Groups are looked up with an inventory query (`has(c8y_IsDeviceGroup)` and the name, with their parents). Items are labelled with their path, e.g. `Europe/Plant Berlin/Line 1`.
- A missing group is created and linked to its parent as a child asset. A nested group which exists without any parent (type `c8y_DeviceSubgroup`, e.g. left behind by an interrupted run) is linked instead of creating a second one. A root group is never moved below another group.
- `description` and `fragments` are only updated when they differ. A fragment counts as unchanged when the existing value contains all values of the manifest, so values added by other tools are kept. An omitted `description` is left alone.
- If several groups match a name (e.g. two root groups called `Europe`), the item fails with the IDs of the matches and its child groups are skipped. Rename or remove the duplicates; tenant-sync does not guess.
- Groups are never unlinked, and devices in the groups are not changed. A group is only deleted when it has `state: absent` and is empty (see [Deleting device groups](#deleting-device-groups)).
- Names must not be empty and must be unique among siblings. The fragments `name`, `type`, `description`, `c8y_IsDeviceGroup`, `c8y_TenantSync` and the platform properties (`id`, `owner`, `childAssets`, ...) can not be set.
- Device groups are synced before global roles, inventory roles and users.

#### Deleting device groups

```yaml
deviceGroups:
  - name: Europe
    groups:
      - name: Plant Paris          # closed: delete the group and its lines
        state: absent
        groups:
          - {name: Line 1, state: absent}
          - {name: Line 2, state: absent}
```

```
  ✓ [deviceGroups] Europe (unchanged)
  − [deviceGroups] Europe/Plant Paris/Line 1 (deleted)
  − [deviceGroups] Europe/Plant Paris/Line 2 (deleted)
  − [deviceGroups] Europe/Plant Paris (deleted)
```

- `state: absent` (the default is `present`) deletes the group if it exists. A group which does not exist is reported as `unchanged: absent`. The group is found the same way as a present group: by name within its parent.
- Child groups are deleted before their parent. The child groups of an absent group must be absent too (or left out of the manifest): validation fails for a present group below an absent one.
- Only an **empty** group is deleted. A group which still has child assets or child devices fails with what is inside, for example `cannot delete device group: it still has 2 child assets (Sensor 1, Sensor 2); move or delete them first`. Its parent then fails as well, since it is not empty either. Devices and other content are never deleted with a group (no cascade).
- An absent group may keep its `description` and `fragments`, so switching between the two states is a one-line change. They are ignored. Validation fails when the `inventoryRoles` of a user who is not absent refer to an absent group, by path or by name.
- The deletes run **after the `users` section**, together with the deletes of the other sections, see [Removing what a manifest created](#removing-what-a-manifest-created).
- A dry run (`--dry`) reads the groups and reports `delete after the users section (fails if not empty)` for each group to delete. When it checks whether a group is empty, it leaves out the child groups which the same run would delete.

### Smart groups

The `smartGroups` section creates smart groups (dynamic groups): groups whose devices are selected by an inventory query instead of being assigned, so every tenant has the same views (for example all Raspberry Pis, or all devices of a type).

```yaml
smartGroups:
  - name: Raspberry Pis
    description: Linux devices named rpi*
    query: "has(c8y_IsLinux) and name eq 'rpi*'"
    table:                     # optional: the device list table of the group in the UI
      columns: []              # the UI default columns
      pageSize: 50
    fragments:                 # optional: extra fragments merged into the managed object
      customer_Owner:
        team: ops
  - name: Bulk update targets
    query: "type eq 'thin-edge.io'"
    invisible: true            # hidden from the group list of the UI
  - name: Old devices
    state: absent
```

```
  ✚ [smartGroups] Raspberry Pis (created)
  ↻ [smartGroups] Bulk update targets (updated): updated query
  − [smartGroups] Old devices (deleted)
```

- A smart group is a managed object with the type `c8y_DynamicGroup` and the `c8y_IsDynamicGroup` fragment. New smart groups get the [`c8y_TenantSync`](#identifying-synced-items) fragment.
- A smart group is identified by its **name** among the smart groups of the tenant. Smart groups are looked up with an inventory query (`has(c8y_IsDynamicGroup)` and the name), so a device group with the same name is not a match.
- `query` is the inventory query language filter which selects the devices (the `c8y_DeviceQueryString` fragment, which the UI builds from its filter editor). An empty string (`query: ""`) means no filter.
- `table` configures the device list table of the group in the UI, which is stored in the `c8y_DeviceColumnsConfig` fragment:
  - `columns` is the list of columns as the UI stores them (`c8y_DeviceColumnsConfig.columns`). The format of a column is defined by the UI, so configure the columns in the UI and copy them from an export (`c8y tenant-sync export --only smartGroups`). An empty list is the UI default columns.
  - `pageSize` is the number of devices per page (`c8y_DeviceColumnsConfig.pagination.pageSize`, the UI default is 20).
  - Each setting is optional and an omitted one is left alone. The current page of the table is UI state and is never synced. A new smart group gets the UI default table with the declared settings applied.
- `invisible: true` hides the smart group from the group list of the UI (`c8y_IsDynamicGroup.invisible`), like the helper groups which the UI creates for bulk operations. `invisible: false` shows it again.
- `query`, `description`, `table`, `invisible` and `fragments` are only updated when they differ, and an omitted field is left alone (a new smart group gets an empty query). `table.columns` is compared and replaced as a whole list, so a column which is missing, extra or in another order is a change. Fragments count as unchanged when the existing value contains all values of the manifest; a changed fragment replaces the whole fragment with the manifest value, as for device groups.
- Smart groups are additive: smart groups which are not listed are never changed or deleted.
- If several smart groups have the name, only those with the declared visibility count (visible groups, unless the entry sets `invisible: true`), so a hidden helper group does not clash with a visible group of the same name. If several still match, the item fails with the IDs of the matches. Rename or remove the duplicates; tenant-sync does not guess.
- `state: absent` (the default is `present`) deletes the smart group if it exists; one which does not exist is reported as `unchanged: absent`. Smart groups are flat (they are not linked into the asset hierarchy and have no child assets), so deleting one never deletes or moves devices. The delete runs in the `smartGroups` section, since inventory roles can not be assigned on smart groups. An absent entry may keep its other fields, so switching between the two states is a one-line change. They are ignored, except `invisible: true`, which deletes the hidden group of that name rather than the visible one.
- Names must not be empty and must be unique. The fragments `name`, `type`, `description`, `c8y_IsDynamicGroup`, `c8y_DeviceQueryString`, `c8y_DeviceColumnsConfig`, `c8y_TenantSync` and the platform properties (`id`, `owner`, `childAssets`, ...) can not be set.
- A dry run (`--dry`) reads the smart groups and reports `create`, the fields to update, `delete` or `unchanged` for each entry. Without a session it lists `ensure smart group` and `delete if it exists`.
- Smart groups are synced after the device groups.

### Dashboards (experimental)

> The `dashboards` section is **experimental**. Cumulocity has no public interface for dashboards, so the section reads and writes the format which the UI uses internally. A new version of the UI can change this format without notice, and the section can break or change with it. Test a dashboard in one tenant before you apply it to others.

The `dashboards` section creates device type dashboards: dashboards which the UI shows on every device of a type. Build a dashboard once in the UI, export it, and apply it to other tenants. The manifest needs no IDs of a tenant.

```yaml
dashboards:
  - name: Overview
    deviceType: thin-edge.io
    applications:              # optional: only show it in these applications
      - cockpit-application-key
    globalRoles:               # optional: only show it to users with one of these roles
      - operators
    source:                    # the file which the UI exports
      path: ./dashboards/overview.json
    files:                     # optional: the files of image and Markdown widgets
      - widget: Logo           # the title of the widget
        source:
          path: ./dashboards/logo.png
  - name: Alarms
    deviceType: thin-edge.io
    dashboard:                 # or the content inline, as `export` writes it
      icon: bell
      columns: 24
      children:
        1:                     # any key which is unique in the dashboard
          componentId: Recent Alarms
          title: Recent alarms
          _x: 0
          _y: 0
          _width: 24
          _height: 6
          config:
            device: {}         # the device being viewed
  - name: Old overview
    deviceType: thin-edge.io
    state: absent
```

```
  ✚ [dashboards] Overview [thin-edge.io] (created)
  ↻ [dashboards] Alarms [thin-edge.io] (updated): updated widgets
  − [dashboards] Old overview [thin-edge.io] (deleted)
```

> **A run overwrites changes made in the UI** to the settings and widgets which the manifest declares. Preview them with `--dry`. If the dashboard has a version history in the UI, the run adds a version by `tenant-sync` to it, so you can restore the overwritten version there.

To copy the dashboards of a tenant with their images, export them to a file:

```sh
c8y tenant-sync export --only dashboards --dashboard-files dashboards --output-file dashboards.yaml
```

IDs differ between tenants, so the manifest uses names and files instead. Each run looks up the IDs in the tenant:

| In the UI | In the manifest |
|-----------|-----------------|
| The device of a widget (`device`, `__target`) | `{}`. The UI replaces it with the device being viewed. A widget which needs a device must have the key, and any device in it is ignored |
| The image or Markdown file of a widget | `files`: the title of the widget (or its key, if several widgets have the title) and the `source` of the file. A run only uploads the file when it differs from the one in the tenant |
| The global roles which see the dashboard (`globalRolesIds`) | `globalRoles`: their names. The entry fails if the tenant does not have a role |
| The data point library entry of a data point (`__template`) | The label of the entry. If the tenant has no such entry, the data point works with its own settings, and the result says that it is not linked |

- A dashboard is identified by its **name and device type**. Dashboards which are not listed are never changed. If several dashboards match, the item fails with their IDs.
- The content is what the UI stores in the `c8y_Dashboard` fragment. Set it in one of two ways:
  - `source`: one JSON or YAML file, such as the file the UI exports, from any [source](#sources). A managed object with a `c8y_Dashboard` fragment works too. Environment variables are not expanded in the file. If the file has the IDs of global roles or uploaded files, name them with `globalRoles` and `files`.
  - `dashboard`: inline. As everywhere in a manifest, write `$` as `$$`.
- `name` and `deviceType` of the entry replace the ones in the content, so one file can be used for several device types.
- Each setting (`icon`, `priority`, `classes`, ...) is compared and replaced as a whole, and an omitted one is left alone. The widgets (`children`) are one setting: a widget which is not in the manifest is removed, except one with an uploaded file, because an export can leave it out.
- `columns` belongs to the widgets. Set `columns: 24` for a dashboard you write by hand: without it, the UI reads the positions and widths as 12 columns, like it does for old dashboards.
- `applications` lists the keys of the applications which show the dashboard, for example `cockpit-application-key` and `devicemanagement-application-key`.
- An omitted `applications` or `globalRoles` is left alone, and a new dashboard is shown in all applications and to all users. To show a limited dashboard to all users again, set `globalRolesIds: all` in the content.
- **Widgets of [UI extensions](#ui-extensions)** need that extension in the application. They can store IDs which tenant-sync does not know, such as a chosen asset. These are written unchanged. The export lists the values which look like an ID, so check them before you apply the dashboard to another tenant.
- Old SCADA widgets, which store a list of fixed devices, can't be declared.
- `state: absent` deletes the dashboard if it exists, but not its uploaded files. An absent entry may keep its other fields; they are ignored.
- A file which a new one replaces stays in the tenant, since old versions of the dashboard use it.
- A dry run (`--dry`) reads the dashboards and reports `create`, the settings to update, `delete` or `unchanged`. A file from a remote source is not downloaded, so it is not compared.
- Dashboards are synced after the global roles. Dashboards of a single device or group, reports and the home dashboard are not supported.

### Users and global roles

The manifest names roles as the Cumulocity UI does. The `globalRoles` section creates *global roles* (user groups in the Cumulocity API), which apply to the whole tenant, and assigns permissions to them; the `users` section creates users (or deletes users marked `state: absent`, see below) and gives them global roles with `users[].globalRoles`. Both are idempotent and **additive by default**: permissions and global roles already present in the tenant but absent from the manifest are kept, so built-in global roles (`admins`, `business`, ...) can be extended and manually managed assignments survive a sync. To manage a list completely, give it `mode: exact`, see [Exact permissions and global roles](#exact-permissions-and-global-roles).

```yaml
globalRoles:
  - name: operators
    description: Read-only access for the operations team
    permissions:
      - ROLE_INVENTORY_READ
      - ROLE_ALARM_READ

users:
  - email: jdoe@example.com      # the userName defaults to the email
    firstName: Jane
    lastName: Doe
    sendPasswordResetEmail: true # email a reset link instead of setting a password
    globalRoles: [operators]     # global roles synced above or already in the tenant

  - userName: svc-dashboard
    email: ops@example.com       # required to create a user whose userName is not an email
    password: ${DASHBOARD_USER_PASSWORD} # injected from the environment
    globalRoles: [operators]

  - userName: old-account@example.com
    enabled: false # keep the account but disable it
```

Global roles are synced before users, so `users[].globalRoles` can reference global roles declared in the same manifest (or global roles that already exist in the tenant). Permissions referenced by `globalRoles[].permissions` must exist in the tenant. Some permissions only appear after subscribing the microservice that provides them, which the `microservices` section (applied earlier) can take care of.

A user needs a `userName` or an `email`, and each defaults to the other:

- Without `userName`, the `email` is used as the userName.
- Without `email`, a `userName` which is an email address (e.g. `jdoe@example.com`) is used as the email **when the user is created**. Cumulocity requires an email for new users, so creating a user whose userName is not an email address (e.g. `svc-dashboard`) without `email` fails with an error. Existing users are not changed, so their email is never replaced by their userName, and existing users without an email can still be updated (e.g. disabled).

For existing users only the fields set in the manifest are compared and updated (empty fields are left alone), with two deliberate exceptions:

- **`password` is only used when creating the user** and never updated afterwards, so re-running the sync doesn't reset credentials. Use `${VAR}` expansion to keep secrets out of the manifest, or prefer `sendPasswordResetEmail: true` to avoid handling passwords entirely.
- **`enabled` defaults to true** and is always managed: a user disabled in the UI is re-enabled on the next sync unless the manifest says `enabled: false`.

#### Exact permissions and global roles

A global role created by the manifest is usually owned by it: removing a permission from the manifest should remove it from the role. Write `permissions` as an object with `mode: exact` (see [Additive and exact lists](#additive-and-exact-lists)):

```yaml
globalRoles:
  - name: operators
    permissions:
      mode: exact                  # additive (default) | exact
      items: [ROLE_INVENTORY_READ, ROLE_ALARM_READ]
  - name: admins                   # built-in global roles can only be extended
    permissions: [ROLE_SMARTGROUP_ADMIN]

users:
  - email: jdoe@example.com
    globalRoles:
      mode: exact                  # jdoe is removed from every other global role
      items: [operators]
```

- `globalRoles[].permissions` with `mode: exact` removes the permissions of the role which are not listed. Built-in global roles (`admins`, `business`, ...) can't use it: validation fails, so a typo can't strip a built-in role.
- If the user running the sync belongs to the global role, a run which would remove a permission from it fails with `refusing to remove permissions from a global role of the user running the sync`, and nothing is changed on that role. A run which only adds permissions is allowed.
- `users[].globalRoles` with `mode: exact` removes the user from the global roles which are not listed. Like exact inventory roles, it is refused for the user running the sync.
- A dry run and a real run list what is removed:

  ```
  ↻ [globalRoles] operators (updated): removed permissions (not listed, mode exact): ROLE_EVENT_READ
  ↻ [users] jdoe@example.com (updated): removed global roles (not listed, mode exact): readers
  ```

#### Missing and removed users

Two optional fields say what tenant-sync does with a user entry:

- `state`: should the user exist? `present` (the default) or `absent`.
- `ifMissing`: what to do when a `present` user does not exist yet. `create` (the default), `skip` or `fail`.

```yaml
users:
  - userName: new-hire@example.com      # created when missing (the defaults)
    email: new-hire@example.com
    sendPasswordResetEmail: true
    globalRoles: [operators]

  - userName: jdoe@example.com          # SSO user, created on first login
    ifMissing: skip
    inventoryRoles:
      - group: Plant Berlin
        roles: [Site operator]

  - userName: svc-dashboard             # must already exist
    ifMissing: fail
    globalRoles: [operators]

  - userName: contractor@example.com    # offboarded
    state: absent
```

| Entry | User missing | User exists |
| --- | --- | --- |
| `state: present`, `ifMissing: create` (defaults) | Create | Update |
| `state: present`, `ifMissing: skip` | Skip (reported as `skipped`) | Update |
| `state: present`, `ifMissing: fail` | Fail the user | Update |
| `state: absent` | Nothing to do (`unchanged`) | Delete |

- `ifMissing: skip` suits SSO users who have not logged in yet: the next run picks them up. With `skip` or `fail` the user is never created, so the entry does not need `email`, `password` or `sendPasswordResetEmail`.
- `state: absent` deletes the user. To only block a login, use `enabled: false`, which keeps the user and their history. An entry with `state: absent` may keep its other fields, `ifMissing` and `password` included, so switching between the two states is a one-line change. They are ignored: `passwordFrom` is not resolved, and the user's global roles, device groups and inventory roles may have state absent too.
- The user running the sync is never deleted: such an entry fails with `refusing to delete the user running the sync`. When that user cannot be looked up, no user is deleted.
- A user that cannot be read (for example because of missing permissions) fails with `read user`. Only a user that does not exist is created, skipped or failed as `ifMissing` says.
- `enabled` stays a separate field: it is the account state in Cumulocity, while `state` and `ifMissing` say what tenant-sync does with the entry.

#### Deleting global roles

```yaml
globalRoles:
  - name: Site staff
    state: absent
```

- `state: absent` (the default is `present`) deletes the global role if it exists. A global role which does not exist is reported as `unchanged: absent`. Cumulocity removes the role from the users who still have it.
- An absent global role may keep its `description` and `permissions`, so switching between the two states is a one-line change. They are ignored. Validation fails when the `globalRoles` of a user who is not absent, or a rule of `loginOptions.sso.accessMappings`, refers to it.
- The built-in global roles (`admins`, `business`, `Cockpit User`, `devices`, `Devicemanagement User`, `Global Manager`, `Global Reader`, `Global User Manager`, `readers`, `Shared User Manager` and `Tenant Manager`) are never deleted: validation fails for them. The Cumulocity API does not mark them, so they are matched by name.
- A global role of the user running the sync is never deleted, so the sync cannot remove its own permissions. Such an entry fails with `refusing to delete a global role of the user running the sync`.
- The delete runs **after the `users` section**, see [Removing what a manifest created](#removing-what-a-manifest-created). A dry run shows `delete after the users section`.

#### Assigning global roles by rule

`users[].globalRoles` gives roles to users the manifest names. The `globalRoleAssignments` section gives roles to (or takes them from) every user who matches a rule, without naming them: users who already exist in the tenant (created by hand, by SSO or by an earlier run) and users which the `users` section creates in the same run alike.

```yaml
globalRoleAssignments:
  - name: admins are auditors          # unique label, shown in the report
    users:
      hasGlobalRole: [admins]
    add: [Auditors]

  - name: staff can read
    users:
      email: ["*@example.com"]
      enabled: true
      exclude: ["svc-*"]
    add: [readers]

  - name: move to new operators
    users:
      hasGlobalRole: [Legacy operators]
    add: [Operators]
    remove: [Legacy operators]
    maxUsers: 50                       # fail instead of changing more users
```

A rule has a `users` selector and at least one of `add` and `remove`. All criteria of a selector must match, and any value of a list may match. `users: {}` selects every user.

| Criterion | Selects users who |
| --- | --- |
| `hasGlobalRole` | have any of the global roles |
| `hasAllGlobalRoles` | have all of the global roles |
| `lacksGlobalRole` | have none of the global roles |
| `userName` | have a userName matching any of the glob patterns |
| `email` | have an email matching any of the glob patterns |
| `enabled` | have this account state |
| `declared` | are (`true`) or are not (`false`) entries of the `users` section |
| `exclude` | do **not** have a userName matching any of the glob patterns |

Glob patterns use `*`, `?` and `[...]` (`[!...]` negates) and ignore case, and they match the whole value: `*@example.com` does not match `jdoe@example.com.evil`.

How rules are applied:

- The section runs right after `users`, so it sees the users created and the global roles assigned there, and the global roles created by `globalRoles`.
- Rules apply **in the order they are written**, so a rule sees what the rules before it changed: with the rules above, a later rule with `hasGlobalRole: [Auditors]` also selects the admins. Each rule is applied once. Only the difference to the tenant is written, so a role which one rule adds and a later rule removes again is not touched, and a second run reports every rule as `unchanged`.
- Roles a rule does not name are never removed.
- Every global role a rule names (in the selector, `add` or `remove`) must exist in the tenant or be declared in `globalRoles`. An unknown name fails the rule with a suggestion, so a typo cannot quietly select nobody (or, with `lacksGlobalRole`, everybody). A global role with `state: absent` can not be added, but it can be removed and used in the selector: it is deleted after this section.

Safeguards:

- Device users (`device_*`) and microservice service users are never selected, and neither are users with `state: absent` in the `users` section.
- Roles are never removed from the user running the sync. Before a rule removes roles, that user is looked up, and the rule fails when it cannot be.
- A rule never removes a role which the user's own `users` entry lists in `globalRoles`: the `users` section would add it back on every run. The report says `kept ... listing it in users[].globalRoles`.
- Likewise, a rule never adds a role which the user's own `users` entry leaves out of a `globalRoles` list with `mode: exact`: the `users` section would remove it again on every run. The report says `not added ... whose users[].globalRoles have mode exact without it`.
- A rule which would leave no enabled user with `admins` fails.
- With `maxUsers`, a rule which would change more users fails. Use it with `remove`, to catch a selector which is wider than intended.

A rule which fails changes nothing, and the rules after it still run. The report has one line per rule, with the number of matching users and the users changed per role (the first 10 names, then a count):

```text
  ↻ [globalRoleAssignments] admins are auditors (updated): 3 users matched; added Auditors to 2 (jdoe@example.com, ops-lead@example.com)
  ✓ [globalRoleAssignments] staff can read (unchanged): 41 users matched
```

A dry run (`--dry`) reads the users and their global roles and reports the same lines with `add` and `remove`, without writing. It includes the users the `users` section would create and the roles it would give them, and the global roles `globalRoles` would create. Without an active session, it lists each rule's `add` and `remove` without comparing them.

Users created by SSO are matched like any other user. If the SSO access mapping is applied on every login, Cumulocity may reset their global roles at the next login, and the next sync gives them back. For roles which depend on the identity provider's claims, use the [access mappings](#login-options) instead.

To start from the users of an existing tenant, `export --only users` writes them with `ifMissing: skip` and their global and inventory roles, see [Exporting users](#exporting-users).

A dry run (`--dry`) reads the users of the tenant and reports what a real run would change, without writing anything: `create user` for a missing user, the profile fields to update, the global roles to assign (and, with `globalRoles` mode exact, to remove), and the inventory roles to add (and, with `inventoryRoles` mode exact, to remove) per device group. A user who is already in the desired state is `unchanged`. A missing user with `ifMissing: skip` is `skipped`, a missing user with `ifMissing: fail` fails, and a user with `state: absent` shows `delete` (or `unchanged` when it does not exist).

### Inventory roles and device group access

Global roles grant permissions on the whole tenant. For least-privilege access, Cumulocity has *inventory roles*: a set of permissions (for example "read measurements" or "manage alarms") which a user gets only on the devices of specific device groups. The `inventoryRoles` section defines the roles, and `users[].inventoryRoles` gives a user roles on a device group:

```yaml
inventoryRoles:
  - name: Site operator
    description: Alarms and operations for one site
    permissions:
      - {scope: ALARM, permission: ADMIN}
      - {scope: OPERATION, permission: ADMIN}
      - {scope: MEASUREMENT, permission: READ}
      - {scope: MANAGED_OBJECT, permission: READ}

  - name: Restart only
    permissions:
      - {scope: OPERATION, type: c8y_Restart, permission: ADMIN}

users:
  - email: berlin-ops@example.com
    inventoryRoles:
      - group: Plant Berlin          # device group name ...
        roles: [Site operator]
      - group: Europe/Plant Paris    # ... or a path of group names
        roles: [Restart only]
```

A permission has a `scope` (`ALARM`, `AUDIT`, `EVENT`, `MANAGED_OBJECT`, `MEASUREMENT`, `OPERATION` or `*`), an optional `type` which limits it to a type or fragment such as `c8y_Restart` (default `*`), and a `permission` level (`READ`, `ADMIN`, or `*` for both; `ALL` is accepted as an alias of `*`).

Inventory roles:

- are matched by **name** and created when missing;
- get their **description** updated when it is set and differs;
- get their **permissions replaced** when the set differs from the manifest (the order does not matter). The manifest owns the definition of a declared role. A role without `permissions` in the manifest keeps the permissions it has;
- are renamed when `renamedFrom` lists their previous names (see below);
- are deleted only when they have `state: absent`. Roles not in the manifest are left alone.

#### Renaming and deleting roles

```yaml
inventoryRoles:
  - name: Site operator
    renamedFrom: [Site operators, Operator (site)]
    permissions:
      - {scope: ALARM, permission: ADMIN}
      - {scope: OPERATION, permission: ADMIN}

  - name: Legacy viewer
    state: absent
```

- `renamedFrom` lists previous names of a role. When no role has `name` but exactly one role has one of the previous names, that role is renamed (and its description and permissions are updated as usual) instead of creating a new role. Users keep the role, because their assignments refer to the role ID. If roles with both the new name and a previous name exist, or several roles have previous names, the role fails as ambiguous and nothing is changed. The error says how to resolve it: delete the role which is no longer needed (for example one created again under the old name), or remove `renamedFrom` to keep both. Once no role has a previous name, `renamedFrom` has no effect and can be removed.
- `state: absent` (the default is `present`) deletes the role if it exists; a role which does not exist is reported as unchanged. Cumulocity refuses to delete a role which is still assigned to a user, so the delete runs **after the `users` section**: users with `inventoryRolesMode: exact` lose the role first, in the same run. If the role is still assigned after that, it fails with the users and device groups which still have it, for example `cannot delete inventory role: still assigned to berlin-ops@example.com on Plant Paris`. Declare those users with the role removed, or revoke it by hand, and run again. tenant-sync never revokes a role from users only to delete it. To name the holders, tenant-sync reads the inventory roles of every user, which only happens when the delete is refused. With `--only inventoryRoles` (no `users` section), the delete runs right after the inventory roles.
- A role with `state: absent` must not have `permissions` or `renamedFrom`. Validation fails when a user's `inventoryRoles` refers to a role with `state: absent` or to a previous name in `renamedFrom` (refer to the new name instead).
- There is no option to delete every role which is not in the manifest: inventory roles have no field to mark who manages them, so this would also delete roles created by other teams in the UI.

A user's inventory roles are applied in the `users` section, after the user is created or updated, and are **additive** by default (see [Exact inventory roles](#exact-inventory-roles) to also remove access):

- `group` is the name of a device group (`has(c8y_IsDeviceGroup)`). The name must match exactly one group, otherwise the user fails with "not found" or "ambiguous" (with the IDs of the matching groups). For groups with the same name, use a path of names separated by `/`, such as `Europe/Plant Berlin`, where each group is a direct child of the previous one. A value with a `/` is first looked up as a plain group name.
- `roles` are inventory role names, declared in `inventoryRoles` or already in the tenant. They are checked when the manifest is applied, so a role which is in neither fails the user with "not found".
- Missing roles are added to the user's existing assignment for the group, or a new assignment is created. Roles and assignments which are not in the manifest are never removed.
- List all roles of a group in one entry: validation fails when two entries name the same group. Entries written differently which find the same group (such as `Plant Berlin` and `Europe/Plant Berlin`) are merged into one assignment with the roles of both.

The `inventoryRoles` section is applied after `globalRoles` and before `users`, so assignments can use roles created in the same run. Device groups are only looked up, never created.

#### Exact inventory roles

With `inventoryRoles` as an object with `mode: exact` (see [Additive and exact lists](#additive-and-exact-lists)), the listed assignments become the user's full inventory access:

```yaml
users:
  - email: berlin-ops@example.com
    inventoryRoles:
      mode: exact                    # additive (default) or exact
      items:
        - group: Europe/Plant Berlin
          roles: [Site operator]
        - group: Europe/Plant Paris
          roles: [Restart only]
```

- On each listed group, the user's roles are set to exactly the listed roles: missing roles are added and other roles are removed. If the user has several assignments on one group, they are merged into one.
- The user's assignments on groups which are not listed are deleted.
- `mode: exact` without `items` (or with an empty list) removes all of the user's inventory access. This is allowed, but `validate` prints a warning so it is not done by accident.
- If a listed group cannot be found, the user fails and no assignment on an unlisted group is deleted, since it could be the missing group.
- The user running the sync cannot use `exact`, so a run cannot revoke its own access. Such a user fails with "refusing to use mode exact for the global roles or inventory roles of the user running the sync".
- Only users with `exact` are affected; all other users stay additive. A user's global roles have their own mode, see [Exact permissions and global roles](#exact-permissions-and-global-roles).

A dry run lists every role which would be removed, per group:

```
→ [users] berlin-ops@example.com (planned): inventory roles on Europe/Plant Berlin: -Reader, merge 2 assignments; inventory roles on Europe/Plant Paris: +Restart only; inventory roles on Plant Hamburg (not listed): -Reader
```

`(not listed)` marks an assignment on a group which is not in the manifest, which a real run deletes. A role which the `inventoryRoles` section of the same run deletes is not listed as removed.

A dry run (`--dry`) reads the inventory roles, device groups and assignments of the tenant and reports what a real run would change, without writing anything:

```
→ [inventoryRoles] Site operator (planned): permissions: +OPERATION:c8y_Restart:ADMIN, -ALARM:*:READ
→ [inventoryRoles] Reader (planned): create with permissions: *:*:READ
→ [inventoryRoles] Plant operator (planned): name: "Plant operators" → "Plant operator"
→ [inventoryRoles] Legacy viewer (planned): delete after the users section (fails if still assigned)
✓ [inventoryRoles] Restart only (unchanged)
→ [users] berlin-ops@example.com (planned): inventory roles on Europe/Plant Berlin: +Site operator, +Reader (new role)
```

- A role to update lists the permissions it gains (`+`) and loses (`-`), and the old and new description. A role to rename shows its old and new name, and a role to delete shows `delete after the users section`. The dry run does not check whether the role would still be assigned then.
- Users of the same dry run already refer to a renamed role by its new name, and no longer by its old name or the name of a deleted role. A user whose `inventoryRoles` have mode exact lists a role to delete as a role they lose, since the users section revokes it before the delete.
- A role or device group which the same dry run would create (declared in `inventoryRoles` or `deviceGroups` but not in the tenant yet) is marked `(new role)` or `(new group)` instead of failing with "not found".
- A user who does not exist yet shows the inventory roles they would get when created.
- A user whose `inventoryRoles` have mode exact also lists the roles they would lose (`-`), see [Exact inventory roles](#exact-inventory-roles).

A real run reports the same details. Without an active session, and for tenants other than the current one in a dry run with `targets`, the dry run lists the desired roles and assignments without comparing them.

### Removing what a manifest created

The `users`, `inventoryRoles`, `globalRoles`, `deviceGroups`, `smartGroups`, `dashboards` and `alarmMapping` sections accept `state: absent`, so the objects an applied manifest created can be removed with a manifest as well. Change each entry to its name and `state: absent`:

```yaml
users:
  - {userName: demo-berlin-ops, state: absent}
  - {userName: demo-contractor, state: absent}
inventoryRoles:
  - {name: Demo site operator, state: absent}
globalRoles:
  - {name: Demo site staff, state: absent}
deviceGroups:
  - name: Demo Europe
    state: absent
    groups:
      - {name: Demo Plant Berlin, state: absent}
```

The deletes run in one run, in an order where nothing is deleted while it is still in use:

1. users, in the `users` section;
2. inventory roles, once the users who had them are gone (Cumulocity refuses to delete an inventory role which is still assigned);
3. global roles;
4. device groups, children first.

Steps 2 to 4 run after the `users` section, and after `globalRoleAssignments` when the manifest has it, so its rules can still select users by a global role which is about to be deleted. With `--only`, they run after the last of these sections which `--only` selects, for example right after `deviceGroups` with `--only deviceGroups`. A second run of the same manifest reports every entry as `unchanged: absent`.

Only empty device groups are deleted, so devices assigned to a group must be moved or deleted first.

Smart groups, dashboards and alarm mappings with `state: absent` are deleted in their own section, since nothing else in the manifest depends on them.

### Login options

The `loginOptions` section configures how users log in: the preferred login mode of the login page, and the settings of the basic, OAI-Secure and single sign-on (SSO) login options.

```yaml
loginOptions:
  preferred: sso            # oaiSecure (recommended), basic or sso; omit to leave it unchanged

  basic:
    forbiddenClients: [WEB_BROWSERS] # basic authentication only for devices and API clients
    trustedUserAgents: []
    forbiddenUserAgents: []

  oaiSecure:
    session:
      absoluteTimeout: 336h  # users log in again after 14 days
      renewalTimeout: 24h
      maximumParallelSessions: 5
      userAgentValidationRequired: false

  sso:
    discoveryUrl: https://idp.example.com/realms/acme/.well-known/openid-configuration
    clientId: cumulocity
    clientSecretFrom:
      env: SSO_CLIENT_SECRET # or clientSecret: ${SSO_CLIENT_SECRET}, or a sops-encrypted clientSecret
    providerName: Acme       # default: the issuer's host
    buttonName: Log in with Acme
    scopes: [openid, profile, email] # the default
    userIdClaim: preferred_username  # default: sub
    userData:                        # the defaults
      email: email
      firstName: given_name
      lastName: family_name
    accessMappings:
      manageRolesOnlyFromAccessMapping: true # keep global roles assigned in Cumulocity which no rule lists
      rules:
        - when:
            - claim: groups
              operator: IN   # EQ (default), NEQ, GT, LT, GTE, LTE, IN
              value: c8y-admins
          globalRoles: [admins]
          applications: [devicemanagement, cockpit]
        - match: any         # all (default) or any of the conditions
          when:
            - {claim: groups, operator: IN, value: c8y-operators}
            - {claim: email, value: ops@example.com}
          globalRoles: [business]
```

The preferred login mode is what the login page offers:

| `preferred` | Login page |
|-------------|------------|
| `oaiSecure` | Username and password, with OAI-Secure tokens (the default for new tenants) |
| `basic` | Username and password, with basic authentication |
| `sso` | Redirects to the SSO provider; the username/password form is hidden |

The tool sets `visibleOnLoginPage` of the login options accordingly. Changing the preferred mode logs out the users of the tenant. Basic authentication keeps working for devices and API clients in every mode, unless `basic.forbiddenClients` or `basic.forbiddenUserAgents` restrict it.

#### SSO from the discovery URL

The SSO login option is generated from the OpenID Connect discovery document of the provider: the issuer, the authorization, token and logout requests, and the JWKS signature verification. The manifest only adds the client ID, the client secret, and the claim and access mappings. Register `https://<tenant domain>/tenant/oauth` as a redirect URI of the client at the provider.

- The client secret is sent in the token and refresh request bodies (`client_secret_post`), or in an `Authorization` header when the provider only supports `client_secret_basic`. It is masked in all output, in every encoding. It comes from `clientSecret` (with `${VAR}` or sops) or `clientSecretFrom.env`; a generated value is refused, since the provider would not know it.
- The endpoints of the discovery document must use https (http only for `localhost`), since the platform sends the client secret and authorization codes to them.
- The generated requests (`authorizationRequest`, `tokenRequest`, `refreshRequest`, `logoutRequest`) and `signatureVerificationConfig` replace the tenant's values as a whole, so fields which are no longer generated, such as an old `Authorization` header, are removed. Fields the platform generates, such as `_type` or `initRequest`, are not sent back; settings the login option carries besides, such as the password strength and two-factor strategy, are sent back unchanged. When the provider has no logout endpoint, an earlier `logoutRequest` is removed.
- `accessMappings.rules` reference global roles (`globalRoles`, sent to Cumulocity as `thenGroups`) and applications by name. They are resolved to IDs when the manifest is applied, and an unknown name fails the SSO login option. A user who matches no rule is denied access.
- `overrides` are merged last into the generated login option, for fields the section does not model (such as `externalTokenConfig`). Write the platform's placeholders as `$${code}`, since `${...}` is expanded from the environment.
- Fields which are not declared are left as they are in the tenant. Each run compares the generated login option with the tenant's and only writes when they differ.

#### Lock-out safeguards

A broken login configuration can lock everyone out of the tenant, so the section works additively and checks before it switches:

- **Nothing is deleted.** Login options are created or updated, never removed. Hiding a login option only sets `visibleOnLoginPage`.
- **The SSO provider is checked first**, also in a dry run: the discovery document must be reachable, its issuer must match its URL, it must list the authorization, token and JWKS endpoints and support the authorization code flow, the JWKS must have at least one key, and the client secret must not be empty. If any check fails, nothing is written and the preferred mode stays as it is.
- **The preferred mode is switched last**, after the other login options are configured. The option of the new mode is made visible before the others are hidden, the result is read back, and if it does not match, the previous visibility is restored.
- **`validate` refuses** an unknown mode, `preferred: sso` without an `sso` section or without any access mapping rule, `preferred: basic` with `forbiddenClients: [WEB_BROWSERS]`, and OAI-Secure sessions shorter than 15 minutes.
- **The run refuses** to forbid basic authentication for web browsers while basic is the preferred mode, to make basic preferred while web browsers are forbidden from it, to hide the SSO button while SSO is the preferred mode, and to add a forbidden user agent which matches this tool's own `User-Agent`. Restrictions which are lifted are applied before the preferred mode changes, and new restrictions after it.
- **`--dry` shows the change**: like the `inventoryRoles` and `users` sections, a dry run reads the tenant's login options (and the global roles and applications of the access mappings) and goes through the same steps as a real run without writing. So it lists each changed field with its old and new value (the client secret only as `***`), what stays unchanged, the new preferred mode, and every refusal above. Without an active session, and for tenants other than the current one in a dry run with `targets` (their credentials are only resolved in a real run), it lists the desired settings without comparing them.

If the SSO provider stops working while `sso` is the preferred mode, users can still reach the tenant with basic authentication through the API (unless it is restricted), for example to set `preferred: oaiSecure` again with this tool.

### SmartREST 2.0 template collections

The `smartrestTemplates` section syncs SmartREST 2.0 template collections from JSON files as exported by the platform UI (Device Management → Device types → SmartREST templates → Export), one collection per file. Point a source at a directory and every `*.json` file in it is synced:

```yaml
smartrestTemplates:
  - source:
      path: ./smartrest # scans for *.json by default

  # or a single file, optionally renaming the collection
  - name: custom_devmgmt
    source:
      path: ./exports/custom_devmgmt.json
```

A collection is stored as a managed object of type `c8y_SmartRest2Template` and matched via its external identity (`c8y_SmartRest2DeviceIdentifier`, the X-Id devices reference), taken from the file's `name` (falling back to `__externalId`). The upsert only writes when the collection actually differs from the file: the request/response template lists are compared **order-insensitively** (sorted by `msgId`), platform bookkeeping fields (`id`, `lastUpdated`, `owner`, ...) are ignored, and the `c8y_TenantSync` annotation never triggers an update by itself, so re-applying an unchanged export performs no writes.

Since the file content must be read, `url` sources are not supported for this section (GitHub release assets work, since they are downloaded first).

### Digital Twin Manager definitions

The `digitalTwin` section creates and updates [Digital Twin Manager](https://cumulocity.com/docs/digital-twin-manager/) property and asset definitions. Each entry of `propertyDefinitions` and `assetDefinitions` is either a definition declared inline, or a `source` of definition files:

```yaml
digitalTwin:
  managedBy: tenant-sync # optional: tag added to every definition the sync writes
  mode: additive         # exact deletes definitions tagged managedBy which are no longer declared

  propertyDefinitions:
    # Definition files: directories are scanned for *.json, *.yaml and *.yml
    - source:
        path: ./dtm/properties

    # A single file by URL (downloaded on each run)
    - source:
        url: https://raw.githubusercontent.com/thin-edge/tiny-edge/refs/heads/main/cumulocity/dtm/tiny_edge_remote_access.json

    # Inline
    - identifier: maxFlow
      contexts: [asset]
      jsonSchema: {title: Maximum flow, type: number, minimum: 0}

  assetDefinitions:
    - source:
        path: ./dtm/assets

    - identifier: Pump
      jsonSchema: {title: Pump}
      composition:
        allowedProperties:
          - identifier: maxFlow
            minOccurs: "1"
        allowedSubAssets:
          - identifier: Valve
      fragments: # additional custom fragments
        icon: {category: devicesAndSensors, name: pump}
```

A definition file holds definitions in the format of the DTM API, as JSON or YAML: the body you would `POST` to `/service/dtm/definitions/properties` or `/assets`. Several definitions can share a file, as a list or as YAML documents separated by `---`:

```yaml
identifier: maxFlow
contexts: [asset]
jsonSchema: {title: Maximum flow, type: number}
---
identifier: minFlow
contexts: [asset]
jsonSchema: {title: Minimum flow, type: number}
```

The key decides the kind: files under `propertyDefinitions` hold property definitions, and files under `assetDefinitions` hold asset definitions. A `kind` field in a document is optional, but a file whose `kind` belongs to the other key fails.

How the sync behaves:

- **Matching**: property definitions are matched by `identifier` and `contexts` (in any order), asset definitions by `identifier`.
- **Order**: property definitions are applied first, then asset definitions. An asset definition is applied after the asset definitions its composition allows as sub-assets.
- **Idempotency**: a definition is only written when a declared field differs. Fields the server generates (such as `$schema` or the default `minOccurs`) do not count as changes, and tags and contexts are compared as sets.
- **Removed schema fields**: when a field is removed from a declared `jsonSchema` (for example `minimum`), it is also removed from the definition. Other top-level fields the manifest does not set (such as `tags` or `composition`) are left as they are. Asset definitions only accept `title` and `description` in their `jsonSchema`; the server builds the rest from the composition.
- **Read-only definitions**: a definition shared from the enterprise tenant or the definition library which differs from the manifest fails without a write.
- **URLs**: a `url` source is downloaded on each run, so it always applies the current content of that URL. Pin it to a tag or commit (instead of a branch) to control when definitions change.
- **Exact mode**: with `mode: exact`, definitions tagged `managedBy` which no manifest entry declares are deleted (asset definitions first). It requires `managedBy`, so definitions created outside the manifest (without the tag) are never deleted. In the default `additive` mode, definitions are never deleted. When a source fails to load or download, the whole section is skipped, so a missing file never deletes definitions.

With includes, inline definitions with the same key replace earlier ones, source entries are all kept, and `managedBy` and `mode` of a later file win when set.

### Smart functions (Data Preparation rules)

The `smartFunctions` section deploys [Data Preparation](https://cumulocity.com/docs/data-preparation/) smart functions (rules). A rule is deployed from a package: a folder laid out like the package archive (`data-prep.yaml`, the bundled smart function and `tests/*.yaml`), or a `.tar.gz` archive exported by the Data Preparation application.

```yaml
smartFunctions:
  # A folder of packages: every folder with a data-prep.yaml and every
  # *.tar.gz/*.tgz archive is a rule
  - source:
      path: ./smartfunctions

  # A single exported archive, with an explicit rule name
  - name: tiny-edge-events
    source:
      path: ./exports/tiny-edge-events.tar.gz
    waitTimeout: 2m # default 60s; 0 does not wait

  # Rule packages published as GitHub release assets
  - source:
      github:
        repo: my-org/my-smart-functions
        release: latest
        assets: ["*.tar.gz"]
```

The rule name defaults to the package folder name, or the archive filename without `.tar.gz`/`.tgz`. Packages are read and validated locally first (also in dry-run mode), so format errors such as MQTT wildcards in `input.topicPattern` show up before anything is uploaded.

A rule is only deployed when its smart function code, configuration (description, tags, disabled, input) or tests differ from the deployed rule, or when its last deployment failed. `--replace` deploys every rule. After the upload, the sync waits for the deployment to finish (`waitTimeout`) and reports errors from the engine as failures.

A `url` source (for example a release asset or any other download link to a `.tar.gz`) is downloaded before the package is read. Dry-run mode does not download it, so the package is only validated in a real run.

#### Inline rules

An entry without a `source` declares the rule in the manifest. It takes the fields of `data-prep.yaml`, the code (inline with `code`, or from a local file with `codeFile`) and optional tests:

```yaml
smartFunctions:
  - name: tiny-edge-events
    description: tiny-edge events to Cumulocity events
    tags: [tiny-edge, event]
    disabled: false
    input:
      topicPattern: "te/device/*///e/*" # transport defaults to mqtt
    codeFile: ./smartfunctions/events.js # or code: |
    tests:
      identify:
        inputs:
          - topic: te/device/dev01///e/zephyr_Identify
            clientID: dev01
            payload: {text: Identify pressed} # objects are sent as JSON
            time: "2026-10-06T08:15:00Z"
        expectedOutput:
          - cumulocityType: event
            payload: {type: zephyr_Identify, text: Identify pressed, time: "2026-10-06T08:15:00.000Z"}
            externalSource: [{externalId: dev01, type: c8y_Serial}]
```

- `name`, `input.topicPattern` and one of `code` or `codeFile` are required. A relative `codeFile` is resolved against the directory of the manifest file that declares it.
- A test input `payload` can be a string, which is sent as it is, with `payloadFormat` defaulting to `json` when the string holds JSON and `text` otherwise. It can also be an object, list or number, which is sent as JSON. Set `payloadFormat: base64` for binary payloads.
- `time` is required on every test input. It is stored in UTC with milliseconds, the format the server returns, so a rule whose tests use another format or time zone still counts as unchanged on the next run.
- `expectedOutput` is a list of objects, a single object, or a string holding a JSON array or object. The string form lets you paste JSON with any indentation, for example from a test run:

  ```yaml
          expectedOutput: |
            [{"cumulocityType": "event", "payload": {"type": "zephyr_Identify", "text": "Identify pressed"}}]
  ```

  The string may also use what is common when copying from JavaScript: trailing commas, unquoted keys and single quotes.

  JSON written directly (without `|`) also works, since YAML reads JSON as it is, but then every line must be indented further than `expectedOutput:`.

For rules with several tests, a package folder is usually easier to maintain: it is the format the Data Preparation application exports, and each test is its own file.

### Target tenants

By default the manifest applies to the current tenant (the `C8Y_*` session). A `targets` section applies it to other tenants instead. Run it once from the parent/management tenant to keep a whole fleet of tenants in sync. The selection modes are additive (the union of all matches):

```yaml
targets:
  allChildren: true                    # every child tenant of the current tenant
  tenants: [t12345, child.example.com] # explicit, by ID or domain
  selector:
    domain: "*.iot.example.com"        # glob matched against the tenant domain
    company: ACME                      # exact company name
  current: true                        # also include the current tenant
                                       # (defaults to true only when nothing else is selected)
```

The selection can be overridden from the command line (any target flag replaces the manifest's selection entirely). To also apply to the current tenant, set `current: true` in the `targets` section:

```bash
c8y tenant-sync run tenant.yaml --all-children
c8y tenant-sync run tenant.yaml --target t12345 --target child.example.com
c8y tenant-sync run tenant.yaml --target-selector "domain=*.iot.example.com"
```

The same manifest can also be run from inside one of its target tenants. A `targets` entry which is the tenant of the session (by ID or domain) is applied as the current tenant, with the session's credentials, since a tenant can only look up its child tenants. To apply a manifest to the session's tenant only, whatever its targets section selects, use `--ignore-targets`:

```bash
c8y tenant-sync run tenant.yaml --ignore-targets
```

Application subscriptions and feature toggles are managed directly from the parent (their APIs address the target tenant by ID). Everything else (tenant options, software/firmware/configuration repositories, device profiles, hooks) runs *inside* each target tenant and therefore needs per-tenant credentials, configured via `targets.credentials`:

```yaml
targets:
  allChildren: true
  credentials:
    mode: serviceUser        # serviceUser (default) | sessions | tenantAdmin | auto
    application: ""          # serviceUser mode: empty = temporary microservice, deleted after the run
    keepSubscriptions: false # serviceUser mode, named application: keep the service users between runs
    roles: []                # serviceUser mode: extra roles for the service users (e.g. for commands and hooks)
    sessionHome: ""          # sessions mode: session dir (default $C8Y_SESSION_HOME, then ~/.cumulocity)
```

- **`serviceUser`** (default) uses the [microservice service user](https://goc8ycli.netlify.app/docs/tutorials/microservice-serviceuser/) pattern: a placeholder `MICROSERVICE` application (no binary, no deployment) is created in the current tenant, subscribed to every target tenant, and its per-tenant service users are fetched via the application bootstrap user. Service users for freshly subscribed tenants can take a few seconds to appear; the tool retries briefly. The service users only exist for the run:
  - **Temporary application (default).** Without `application`, every run creates its own application with a unique 22-character name (`tenant-sync-<time>-<random>`, so concurrent runs don't clash) and deletes it when the targets are done, also when a section fails or the run is interrupted with Ctrl+C. Deleting the application unsubscribes every target tenant, which removes the service users and so their credentials. If a run is killed before it can clean up, a later run removes temporary applications older than 24 hours.
  - **Named application.** With `application: <name>` (microservice names must be under 23 characters) the application is created if missing and kept, but unsubscribed from the targets after the run, which removes the service users. Set `keepSubscriptions: true` to keep the subscriptions (and the service users) between runs, as earlier versions did: runs then skip subscribing again, but the service users stay valid in every target tenant.
  - **Roles.** The service users only get the roles of the sections the manifest declares (and `--only` selects), plus read access to the tenant, applications and inventory for lookups. A manifest which only sets tenant options gets no user management or inventory admin roles. `features`, `microservices`, `extensions` and `tenants` run with the credentials of the current tenant and need no service user roles. `applications` also runs with them, except the entries with `owner: target`, which need application management and tenant management (to subscribe the copy) in the target tenant, so only a manifest with such an entry requests those roles. `commands` and hooks run with the service user's credentials and may call any API, so a run with them, or with `keepSubscriptions` (where different manifests would otherwise change the application's roles back and forth), gets the roles of all sections. Add roles which commands or hooks need beyond those with `roles`, e.g. `ROLE_ALARM_ADMIN`.
  - **Microservices first.** Some roles are defined by microservices (e.g. `ROLE_DEPLOYMENT_*` by `deployment-admin-api`), and Cumulocity refuses to subscribe an application to a tenant which does not have all of its required roles. So the `microservices` section runs for every target which needs a service user before the application is subscribed, and is not run again in the target's own pass. Its section hooks run then too, with the credentials of the current tenant, and before the target's global `pre` hooks.
  - **Existing subscriptions.** A tenant's service user gets its roles when the tenant is subscribed. When the service user of a target has other roles than the run needs (e.g. the tenant was subscribed by an older version, or by a run with another manifest), the tool subscribes the named application to that tenant again, which creates a new service user with the current roles.
  - **Upgrading.** Earlier versions kept an application named `tenant-sync` subscribed to every target. A run without `application` no longer uses it: delete it (for example with `c8y microservices delete --id tenant-sync --unsubscribeAll`) to remove its service users, or set `application: tenant-sync` to keep using it.
- **`sessions`** reads [go-c8y-cli session files](https://goc8ycli.netlify.app/docs/gettingstarted/#sessions) and matches them to each target by tenant ID and then by domain. Encrypted sessions are not supported: the run fails with a clear error listing tenants without a matching session.
- **`tenantAdmin`** logs in to each target with the admin credentials of its entry in the [`tenants`](#provision-child-tenants) section: `adminName` and the admin password (`adminPass`, an `env` reference, or a generated value from the secrets file). It needs no placeholder microservice and no session files, so it suits tenants which this tool creates and manages, e.g. from a CI runner. Targets are matched to `tenants` entries by ID and then by domain. The credentials are checked before any section runs; the run fails for a target without a matching entry, with `sendPasswordResetEmail` (the password is not known), with a password generated in this run for a tenant which already existed (the secrets file was lost), or whose admin login is rejected (the password was changed or two-factor authentication was enabled).

- **`auto`** combines the two: targets whose `tenants` entry has a known admin password that logs in use the `tenantAdmin` credentials, and all other targets get a service user as in the `serviceUser` mode (with the same temporary application, roles and cleanup). So one run can create a tenant with a generated password and configure it as its admin, and configure the tenant's existing siblings with service users. A target falls back to a service user, with a note in the output, when its entry has no known password (`sendPasswordResetEmail`, no `adminPass`, or a password generated in this run for a tenant which already existed) or its admin login is rejected (changed password, two-factor authentication). Targets without a `tenants` entry get a service user without a login attempt. When every target logs in as its admin, no application is created. Unlike service users, the admin credentials are the tenant's own and stay valid after the run.

#### Applying targets concurrently

By default the targets are applied one after another. `targets.workers` applies several targets at the same time, which shortens runs over many tenants, since most of the time is spent waiting on the platform:

```yaml
targets:
  allChildren: true
  workers: 4 # default 1 (one after another); 1 to 20
```

The `--workers` flag, which go-c8y-cli uses for its own concurrent requests, overrides it:

```bash
c8y tenant-sync run tenant.yaml --all-children --workers 4
```

Go-c8y-cli releases after v2.60.0 also pass `--workers` placed before the extension name (`c8y --workers 4 tenant-sync run ...`), as well as a `workers` value set in the go-c8y-cli settings. With older versions, give `--workers` after `tenant-sync`, since they pass only `--dry` and `--insecure` from the flags before the extension name. Without the flag, the go-c8y-cli workers setting `C8Y_SETTINGS_DEFAULTS_WORKERS` applies, then `targets.workers`. A setting above 20 is capped at 20 with a warning, since go-c8y-cli allows more workers for its own commands.

- **Order.** The `tenants` section still runs once first, then the targets are resolved and every [source](#sources) is resolved once. Microservices and web applications owned by the parent tenant are still created and uploaded once: a target which needs one while another target uploads it waits for that upload. The sections of one target run in the usual order.
- **Failures.** A failing target stops only itself, but no further targets are started after it, so a broken manifest is not applied to the whole fleet. The targets already running finish. The run fails with the errors of every failed target, each naming its tenant, and [`--retry-failed`](#retrying-failed-items) applies the failed sections of each target again. With [`--on-error continue`](#continuing-after-a-failed-target) the remaining targets are applied too. Ctrl+C stops all targets, and the credentials are still released.
- **Output.** The lines of each target are collected and printed as one block, headed by `🏢 Tenant: ...`, when the target is done. On a terminal the [live progress view](#progress-output) shows the running targets below the blocks. With plain output (CI, logs, `--noProgress`) a progress line is printed when a target starts and ends instead (`▶ t12345 (acme.example.com) started`, `✓ t12345 (acme.example.com) done (12.3s)`, `✗ t12345 (acme.example.com) failed (12.3s)`). With `--verbose` or `--debug` the lines are printed as they happen instead, each prefixed with the tenant ID (`[t12345]`). Log lines on stderr (such as `Retrying request` warnings) are not grouped with their target; the retry warnings of Cumulocity requests name it with a `tenant=` attribute. The reports are the same as for a sequential run.
- **Progress.** See [Progress output](#progress-output) for the live view, the heartbeat lines of plain output and the GitHub Actions groups.
- **Hooks.** Hooks run per target, so the hooks of different targets can run at the same time. A hook which writes to a fixed file or depends on global state may break: use per-tenant paths, for example with `$C8Y_TENANT`.
- **Load on the platform.** All targets usually live on the same Cumulocity instance, so concurrent targets multiply the request rate. Values of 2 to 5 suit most fleets; measure before going higher. Software uploads within a target still use `--concurrency`, so the worst case of concurrent uploads is the product of both values. `429` responses are retried (see [Retries and timeouts](#retries-and-timeouts)).

#### Continuing after a failed target

By default no further targets are started after one stops with an error, so a broken manifest is not applied to the whole fleet. With `--on-error continue` the run continues, so one tenant with a problem does not hold up the others:

```bash
c8y tenant-sync run tenant.yaml --all-children --on-error continue --report report.json
```

- **What stops a target.** A failing `pre` hook (of the target or of a section), or a section which can't run at all, for example because its existing items can't be listed. The remaining sections of that target are skipped. A failed item is different: it is recorded, and the run continues with the next item, section and target, with either value of `--on-error`.
- **Result.** Every selected target is attempted, one after another or with `--workers`. The run then prints the summary with the failed items of all targets, and fails with exit code `1` and the errors of all targets which stopped, each naming its tenant. The `error` field of the [report](#run-reports) holds the same list. `--fail-on-change` exits `1` too, since errors win.
- **Credentials.** A target whose own credentials can't be obtained (no matching session, a rejected admin login, a refused subscription of the credentials application) is left out and reported as failed, and the other targets are applied. With `--on-error stop` it stops the run before any target is applied.
- **What still stops the run.** Everything before the targets which is not specific to one of them: the `tenants` section, looking up the targets, creating the credentials application, and the hooks of the `microservices` section when it runs [before the credentials are created](#target-tenants). Ctrl+C also stops the run: no further targets start.
- **Retries.** With [`--retry-failed`](#retrying-failed-items), only the targets which failed are applied again, including those without credentials. A target whose `pre` hook failed is not retried and stays in the errors of the run.

In multi-tenant runs every result line and the hook environment (`C8Y_TENANT`, `C8Y_USERNAME`, `C8Y_PASSWORD`) are scoped to the tenant being applied, and the header of each tenant names its domain and company next to its ID:

```
🏢 Tenant: t12345 (acme.eu-latest.cumulocity.com, Acme Corp)
  ✓ [microservices] t12345: cloud-remote-access (unchanged): not subscribed
  ↻ [features] t12345: mqtt-service.smartrest (updated): enabled
```

#### Progress output

The run shows its progress in one of two ways. Results and the blocks of the targets always go to stdout; the progress goes to stderr.

- **Live view** (on a terminal). A status area at the bottom of the terminal, drawn with the same progress library as go-c8y-cli (in color, unless `NO_COLOR` is set), shows an overall bar and a line per running target: its domain, its tenant ID, the section it runs, a bar and count of its sections, and its elapsed time. The columns have a fixed width, so they don't move as targets move from section to section; on a narrow terminal the section bar is left out and long domains and section names are shortened with …. The finished target blocks are printed above the status area. When the run ends, fails or is stopped with Ctrl+C, the status area is removed and a final line is left in its place:

  ```text
    Tenants   ━━━━━━━━━━━━━━━━━━━─────────────   7/12   58%  ✗ 1 failed  1m42s
    ⠹  tedge-dev02.preprod.c8y.io  t297258648  deviceProfiles   ━━━━━━━━──  23/25    35s
    ⠼  tedge-dev10.preprod.c8y.io  t297258683  users            ━━━━━─────  15/25    20s

    ✗ 12 tenants (1 failed) in 1m53s
  ```

  The steps which have no target lines show a spinner while they run and leave a line when they are done: resolving the sources, subscribing the microservices before the service users are created (`✓ Microservices: 12 tenants in 8s`), preparing the credentials of the targets, and removing the temporary credentials at the end.

  The live view is also used when the targets run one after another (`--workers 1`). With a single target it shows just the line of that target.

- **Plain output** (CI, logs, files). Lines only, as described under [Applying targets concurrently](#applying-targets-concurrently). While more than one target runs, a heartbeat line is printed every 30 seconds, so a long run is never silent:

  ```text
  ⏳ 7/12 tenants done (1 failed), running: t108 acme.example.com (software), t109 beta.example.com (firmware)
  ```

  Inside GitHub Actions (`GITHUB_ACTIONS=true`) the block of each finished target is wrapped in a collapsible group named after the tenant, its outcome and its duration, and a failed target also gets an error annotation with the first line of its error. This applies to every run with more than one target, also one after another:

  ```text
  ::group::✓ t104 (acme.example.com) 14.2s
  ...
  ::endgroup::
  ::error title=t105 (beta.example.com) failed::hooks.pre: gate: exit status 1
  ```

The live view is chosen automatically when all of these hold, otherwise the output is plain:

- stderr is a terminal. The go-c8y-cli variable `C8Y_FORCE_STDERR_TTY` overrides the check (`true` treats stderr as a terminal, `false` as not).
- No CI is detected: none of `CI`, `GITHUB_ACTIONS`, `GITLAB_CI`, `BUILDKITE`, `TF_BUILD`, `JENKINS_URL` or `BUILD_NUMBER` is set to a value other than empty, `false` or `0`.
- `TERM` is not `dumb`.
- Neither `--verbose` nor `--debug` is given.
- The go-c8y-cli setting `C8Y_SETTINGS_DEFAULTS_NOPROGRESS` is not `true`.

`--progress` forces the live view and `--noProgress` forces plain output (giving both is an error). They mirror the go-c8y-cli flags of the same name, but give them after `tenant-sync`: go-c8y-cli does not pass them to extensions when they are placed before the extension name.

```bash
c8y tenant-sync run tenant.yaml --all-children --workers 4 --noProgress
```

#### Confirmation

A run which changes other tenants than the one of the session (targets, or child tenants created by the `tenants` section) asks before it changes anything, with the same prompt as the go-c8y-cli commands. Each tenant is one job, and the `tenants` section is a job of its own, asked first. When there is more than one job, an overview of the whole run is shown once above the first question:

```text
Apply tenant.yaml to 12 tenants on https://parent.example.com
  t100  parent.example.com  (current tenant)
  t101  customer-a.example.com
  t102  customer-b.example.com
  … and 9 more (--verbose lists all)
Sections: all
? Confirm (job: 1)
Apply tenant.yaml on host parent.example.com (tenant t100)
[y] Yes  [a] Yes to All  [n] No  [l] No to All (y) 
```

| Answer | Result |
|--------|--------|
| `y`, `yes` or Enter | Apply this job, and ask about the next one |
| `a` | Apply this job and all remaining ones |
| `n`, `no` | Skip this job, and ask about the next one |
| `l` | Skip this job and all remaining ones; the jobs confirmed before are still applied |

All questions are asked before the first change. Any other answer is asked again. Tenants which the `tenants` section still has to create have no job of their own: the question of the `tenants` job names those the targets select, and confirming it creates them and applies the manifest to them. Declining it leaves them out. When no job is confirmed, or on Ctrl+C, the run stops with exit code `1` and nothing is changed. Skipped tenants are not part of the report.

The prompt is only shown when it can be answered. It is skipped when:

- stdin or stderr is not a terminal (pipes, scripts, a manifest read from stdin), with the same `C8Y_FORCE_STDERR_TTY` override as the progress view.
- CI is detected (the variables listed above), or the go-c8y-cli CI mode is on (`C8Y_SETTINGS_CI=true`).
- `--dry` is given, since a dry run changes nothing.
- `--force` (`-f`) is given, or the go-c8y-cli setting `C8Y_SETTINGS_DEFAULTS_FORCE` is `true`.

`--confirm` (or `C8Y_SETTINGS_DEFAULTS_CONFIRM=true`) asks also when the run changes only the current tenant, and wins over `--force`, as in go-c8y-cli. It fails when there is no terminal to answer on.

Give `--force` and `--confirm` after `tenant-sync`: go-c8y-cli does not pass them to extensions when they are placed before the extension name. Up to v0.15.0, `--force` replaced existing binaries; that is now `--replace`.

### Provision child tenants

A management or enterprise tenant can create its child tenants from the manifest. An MSP onboarding a customer, or a platform team adding a site, declares the tenant in git and runs one command: the `tenants` section creates the tenant, and the [`targets`](#target-tenants) section applies the rest of the manifest to it in the same run.

```yaml
# customer-a.yaml, applied with the credentials of the parent tenant
tenants:
  - domain: customer-a.eu-latest.cumulocity.com  # unique key: the full domain
    id: customer-a                               # optional: generated by the platform when omitted
    company: Customer A
    adminName: admin
    adminEmail: admin@customer-a.example.com
    adminPasswordFrom:
      generate: customer-a-admin                 # stored in the secrets file
    contactName: Jane Doe
    contactPhone: "+49 123 456"
    customProperties:
      externalReference: CRM-1234
    applications: [devicemanagement, cockpit]   # subscribed when missing; {mode: exact, items: [...]} also unsubscribes the others

# Configure the new tenant in the same run
targets:
  tenants: [customer-a.eu-latest.cumulocity.com]

tenantOptions:
  - category: onboarding
    key: crm.reference
    value: CRM-1234

globalRoles:
  - name: operators
    permissions: [ROLE_INVENTORY_READ, ROLE_ALARM_READ]
```

```bash
c8y tenant-sync run customer-a.yaml --dry   # preview, nothing is written
c8y tenant-sync run customer-a.yaml
```

```
  ✚ [tenants] customer-a.eu-latest.cumulocity.com (created): created: customer-a; admin password from ${generate:customer-a-admin}; subscribed: devicemanagement, cockpit

🏢 Tenant: customer-a (customer-a.eu-latest.cumulocity.com, Customer A)
  ✚ [tenantOptions] customer-a: onboarding/crm.reference (created)
  ✚ [globalRoles] customer-a: operators (created): assigned permissions: ROLE_INVENTORY_READ, ROLE_ALARM_READ

🔐 Generated 1 value(s): customer-a-admin
   Saved to customer-a.secrets.yaml (unencrypted, permissions 0600)
```

- **Matched by domain.** Each entry is matched (case-insensitively) against the domains of the child tenants of the current tenant. Use the full domain as the platform stores it, so the entry matches on the next run and can be used in `targets.tenants`.
- **Created when missing.** Creating a tenant requires `company` and one admin password option: `adminPass` (supports `${VAR}` and `${generate:NAME}`), `adminPasswordFrom` (a [secret reference](#secret-references) to an environment variable or a [generated value](#generated-values)), or `sendPasswordResetEmail: true` (requires `adminEmail`). The options are mutually exclusive. The result line shows the ID of the new tenant (`created: t1234567`).
- **Tenant ID (optional).** Without `id`, the platform generates the tenant ID. Set `id` to choose it yourself, e.g. to match a customer number, or to reference the tenant by a known ID in `targets.tenants` or scripts. It is only used when creating the tenant, since a tenant ID can never be changed: if the tenant with the domain exists with another ID, or the ID is already used by a tenant with another domain, the entry fails instead of changing anything. The platform enforces its own rules for tenant IDs; the manifest only rejects IDs with spaces, dots, colons or slashes (a value with a dot would be read as a domain in `targets.tenants`).
- **Updated when different.** For an existing tenant only `company`, `contactName`, `contactPhone` and `customProperties` are updated, and only when they differ. Custom properties are merged: keys not in the manifest are kept. The domain and the admin credentials of an existing tenant are never changed (a password generated for an existing tenant is reported as `not applied`).
- **Never deleted.** Tenants not in the manifest are left alone, and tenants are never deleted or suspended.
- **Subscriptions.** `applications` are subscribed to the tenant when missing (also for existing tenants); other subscriptions are kept. With `{mode: exact, items: [...]}` (see [Additive and exact lists](#additive-and-exact-lists)) the tenant is also unsubscribed from the applications which are not listed, including the default subscriptions a new tenant gets from the platform. Applications owned by the tenant itself and the credentials application of the `targets` section are never unsubscribed, and an application whose subscription only its owner tenant can change is kept with a note. The [`microservices` and `applications`](#subscriptions) sections with `targets` can also unsubscribe single applications.
- **Runs once, before the targets.** The section runs once per run with the credentials of the current tenant (not per target), before the targets are resolved. A tenant created in the run can therefore be selected by `targets` (by domain, `allChildren` or `selector`) and configured by every other section. Global hooks run per target and so after this section; `hooks.sections.tenants` runs around it.
- **Configure tenants with their admin credentials.** With `targets.credentials.mode: tenantAdmin`, the other sections log in to each tenant as its admin, using the password from the `tenants` entry. To also configure tenants which are not in the `tenants` section (or whose admin password is not known) in the same run, use `mode: auto`: they get a temporary service user instead. The first run creates the tenant and configures it; later runs find the generated password in the secrets file and use it again. Keep the secrets file between runs: in CI, commit it encrypted with [sops](docs/sops.md) (remove `*.secrets.yaml` from `.gitignore` and add a `.sops.yaml` creation rule for `\.secrets\.yaml$`), and commit it back after a run which generated a value.

  ```yaml
  tenants:
    - domain: customer-a.eu-latest.cumulocity.com
      company: Customer A
      adminName: admin
      adminEmail: admin@customer-a.example.com
      adminPasswordFrom:
        generate: customer-a-admin
  targets:
    tenants: [customer-a.eu-latest.cumulocity.com]
    credentials:
      mode: tenantAdmin
  ```
- **`--only tenants`** only provisions the tenants: the targets are not resolved and no other section runs. `--only` without `tenants` skips the section.
- Most tenants are not management or enterprise tenants: creating child tenants requires the tenant management permissions of a parent tenant. With the `sessions` [credentials mode](#target-tenants), add a go-c8y-cli session for the new tenant (matched by its domain) before the run which configures it; the default `serviceUser` mode needs no extra step.
- `export` does not include child tenants, since they are not part of the current tenant's configuration.

### Hooks

Pre and post hooks run arbitrary commands around the sync, for example go-c8y-cli calls for anything outside the manifest's scope. Hooks execute via `sh -c` from the manifest directory with the current environment (including the `C8Y_*` session variables) passed through. A failing pre hook aborts the run (with [`--on-error continue`](#continuing-after-a-failed-target), only the target it ran for); post hooks always run (also after section failures) and their failures are reported without aborting. Hooks run regardless of `--only`, and are only printed (not executed) in dry-run mode. In multi-tenant runs hooks execute once per target tenant (with [`targets.workers`](#applying-targets-concurrently) above 1, the hooks of different targets may run at the same time), with `C8Y_TENANT`, `C8Y_USERNAME` and `C8Y_PASSWORD` overridden to that tenant's resolved credentials (and `C8Y_TOKEN` cleared).

```yaml
hooks:
  pre:
    - name: show session
      run: c8y currenttenant get --select name -o csv
  post:
    - run: c8y inventory list --query "has(c8y_TenantSync)" --select id,name -o csv
```

Hooks can also be scoped to a single section under `hooks.sections.<sectionName>`. They run immediately before/after that section, and (unlike the global hooks) are skipped when the section is excluded by `--only`. The same failure semantics apply: a failing section pre hook aborts the run, post hook failures are reported without aborting.

```yaml
hooks:
  sections:
    software:
      pre:
        - run: ./scripts/build-packages.sh
      post:
        - run: c8y software list --pageSize 100 -o csv
```

### Commands

The `commands` section runs named groups of arbitrary shell commands as the last section, for anything declarative sections don't cover (creating devices, registering external IDs, smoke tests, ...). The **actions within a group run in sequence** (a failing action skips the rest of its group, reported as `skipped`), while **separate groups run concurrently** with each other, so order-dependent steps go in one group, and independent work goes in separate groups:

```yaml
commands:
  - name: seed-devices
    actions:
      - c8y devices create --name "foo"
      - c8y devices create --name "foo2"

  # runs at the same time as seed-devices
  - name: smoke-test
    actions:
      - c8y currenttenant get --select name -o csv
```

Commands execute like hooks: via `sh -c` from the manifest directory, with the `C8Y_*` session variables passed through (scoped to the target tenant in multi-tenant runs), printed but not executed in dry-run mode. Unlike a failing pre hook, a failing action does not abort the run. It fails its group and is reflected in the summary and exit code.

### Device profiles

Device profiles bundle firmware, software and configuration. A profile is essentially a set of links to existing repository items. By default each reference is looked up in the tenant and resolved to its binary URL; that's why the `deviceProfiles` section runs **after** the repository sections, so the referenced items can be synced by the same manifest. References to items outside the manifest must already exist in the tenant, otherwise the profile fails with a lookup error.

Alternatively a reference can set `url` explicitly (e.g. for an externally hosted binary), which skips the repository lookup entirely. The special values `none` and `"-"` also skip the lookup but leave the `url` off the profile entry altogether. This is useful when the devices resolve artifacts by name/version themselves and the referenced item doesn't exist in the tenant at all:

```yaml
deviceProfiles:
  - name: rpi4-base
    deviceType: raspberrypi4-64
    firmware:
      name: core-image-tedge-raspberrypi4-64
      version: "20240115103000"
    software:
      - name: tedge
        version: 1.6.2
        type: apt # optional software type (disambiguates the lookup)
        action: install
      # An explicit url skips the repository lookup
      - name: sensor-agent
        version: 2.1.0
        url: https://example.com/packages/sensor-agent_2.1.0.deb
      # url: none (or "-") additionally leaves the url off the profile entry
      - name: managed-by-device
        version: 3.0.0
        url: none
    configuration:
      - name: mosquitto
        type: mosquitto.conf
```

#### Selecting versions by semver

Instead of an exact `version`, a firmware or software reference can set `versionSelector` to pick a version from the versions of that item in the tenant, compared by [semantic versioning](https://semver.org) (so `1.10.0` is newer than `1.9.0`):

| `versionSelector` | Selects |
|-------------------|---------|
| `latest` | The highest version |
| `latest-N` | The Nth version before the highest, e.g. `latest-1` is the second highest |
| A semver constraint, e.g. `^1.2`, `~1.6.0`, `">=1.0, <2.0"`, `1.x` | The highest version which matches the constraint |
| An exact version, e.g. `1.6.2`, `"20260528.1440"` | That version: the one written exactly so, otherwise the one which is equal in semver (`1.6.2` finds `v1.6.2`) |
| `=<version>`, e.g. `=nightly` | A version which is not semver, written exactly so |

```yaml
deviceProfiles:
  - name: rpi4-latest
    deviceType: raspberrypi4-64
    firmware:
      name: tedge-rugix-pi
      versionSelector: latest
    software:
      - name: tedge
        type: apt
        versionSelector: ^1.6       # highest 1.x version from 1.6.0
      - name: tedge-inventory-plugin
        versionSelector: latest-1   # the version before the latest
        includePrereleases: true    # also consider versions such as 1.2.0-rc1
```

- `version` is always an exact version, so a version which is literally called `latest` is used with `version: latest`. `version` and `versionSelector` are mutually exclusive.
- The version is selected every time the manifest is applied, after the repository sections, so a profile follows the versions which the same manifest synced. The profile entry contains the selected version (e.g. `1.10.0`), and the profile is only updated when the selection changes.
- Versions which are not valid semver (e.g. `nightly`) are ignored. Versions with a `v` prefix, two parts (`1.2`) or build timestamps (`20261104.2250`) are accepted. Versions which are equal in semver (`1.2` and `1.2.0`) count once.
- Prereleases (a `-` suffix such as `1.2.0-rc1`) are skipped unless `includePrereleases: true` is set. Package revisions written with a `-` (e.g. `1.2.3-1`) also count as prereleases in semver. With constraints, a prerelease is matched by the release it leads up to: `1.5.0-rc1` matches `^1.0`, and `2.0.0-rc1` does not match `<2.0.0`.
- `url: none` still selects the version, and only leaves out the url.
- The profile fails with an error which explains why when no version qualifies.

### Deployment Manager (private preview)

> [!WARNING]
> The Deployment Manager is in **private preview**. It is not generally available, so it only works in tenants which are subscribed to the `deployment-admin-api` microservice, and its API may still change. This section may change with it. Every run which uses the section prints a note saying so.

The `deploymentManager` section manages the deployments of the Deployment Manager: gated rollouts of firmware, software and configuration to the devices which poll a deployment. A deployment (a rollout profile) is matched by its `key`, and its versions (the API calls them target states) by `version`. Like the other [additive and exact lists](#additive-and-exact-lists), `deployments` is a plain list (deployments which are not listed are never changed) or `{mode: exact, items: [...]}`, which also deletes the deployments which are not listed.

```yaml
deploymentManager:
  deployments:
    - key: linux-fleet              # letters, digits, _ and -
      name: Linux fleet
      gateController: stepped
      priorityResolution: 10000     # only used when the deployment is created
      gateConfiguration:
        steps:
          - id: canary
            threshold: 1%           # of priorityResolution: 100 here
            preconditions: [{type: minTimeInStep, value: 1h}]   # or PT1H
          - id: everyone
            threshold: 100%         # or the number of priorities: 10000
      safetyConditions:
        - {type: MAX_ERROR_RATE, value: 0.05, action: PAUSE}
      activeVersion: 1.1.0          # publish this draft, or roll back to it
      versions:
        - version: 1.0.0
          modules:
            - selectionCriteria: []   # every device
              payload:
                software:
                  # from the software repository: the latest 1.x version
                  # when the version is created (url filled in)
                  - {name: tedge, softwareType: apt, versionSelector: ^1.0, action: install}
                  - {name: htop, version: latest, softwareType: apt, action: install}  # as written
        - version: 1.1.0
          draft: true
          modules:
            - selectionCriteria: [{key: architecture, op: equals, value: arm64}]
              payload:
                firmware: {name: core-image, version: "2026.11", url: "https://example.com/core-image.swu"}
    - key: retired-fleet
      state: absent                 # deletes the deployment and all its versions
```

- **Settings** (`name`, `description`, `gateController`, `allowClientSuppliedPriority`, `status`, `statusReason`, `safetyConditions`) are only updated when they are set and differ. `status` is left alone when omitted, so a rollout which the emergency stop service paused stays paused.
- **Renaming**: a key can not be changed (it also names the `c8y_Deployment_<key>` fragments of the devices), so list the previous keys in `renamedFrom`:
  ```yaml
  - key: linux-fleet
    renamedFrom: [linux-fleet-old]
  ```
  When no deployment has `key` but one has a previous key, the deployment is created under the new key with the settings of the old one which the manifest leaves out (description, gate configuration without its progress, safety conditions, priority resolution, status) and with its versions which the manifest doesn't list (copied as they were stored, drafts as drafts). The old active version stays active unless `activeVersion` says otherwise. Then the old deployment is deleted; it is kept when anything of the rename failed. When the new key exists already (for example it was created again by hand), the deployments with a previous key are simply deleted. Several existing previous keys fail as ambiguous. Devices keep the fragments of the old key: they have to poll the new key to take part in the rollout, and they start it again.
- **`priorityResolution`** can never change after the deployment is created. An existing deployment with another value fails instead of being changed, unless `recreateOn` lists it (see below).
- **Recreating**: some changes can't be applied to an existing deployment. `priorityResolution` and published versions never can, and the API may refuse a `gateController` or `gateConfiguration` change (for example while a step is active). List those settings in `recreateOn` to recreate the deployment under the same key instead of failing:
  ```yaml
  - key: demo
    priorityResolution: 1000
    recreateOn: [priorityResolution, gateController, gateConfiguration, versions]
  ```
  - A different `priorityResolution` recreates the deployment right away, and so does a published version whose modules or description differ from the manifest when `recreateOn` lists `versions`. The changed versions are then created from the manifest (with their repository references resolved again, before anything is deleted, so an unresolved reference changes nothing) and stay published; the other versions are copied. A `gateController` or `gateConfiguration` change is first applied in place, which keeps the rollout progress; the deployment is only recreated when the API refuses the update (400, 409 or 422; a 412 from a gate controller writing at the same moment fails as before).
  - The deployment is deleted and created again with the manifest's settings, and with the settings the manifest leaves out kept from the old one (description, gate configuration without its progress, safety conditions, status), as for a rename. Every version is copied as it was stored and in its original order (drafts as drafts; versions with `state: absent` are not copied), so published versions keep what they were published with. The old active version stays active unless `activeVersion` says otherwise. Then the manifest's versions are synced as usual.
  - The new deployment is `PAUSED` while its versions are copied, so nothing is rolled out from a partial copy, and then gets its old status (or the manifest's `status`). If a copy fails, the deployment is left `PAUSED` and the result lists the versions which were not copied; set its status once it is complete.
  - Devices keep polling the same key, but the rollout progress (opened steps, approvals) is reset, and the devices take part in the rollout again.
  - A dry run shows `delete and create again` with the reason and the versions it would copy.
  - Without `recreateOn`, a refused `gateController` or `gateConfiguration` update, or a changed published version, fails with a hint to add it.
- **Step thresholds** of the `stepped` gate controller can be percentages of `priorityResolution` (`30%`, `12.5%`). They are converted to the number of priorities, rounded to the nearest, with the resolution of the manifest, the existing deployment's (it never changes), or the API default of 10000 for a new deployment. `100%` is always the whole resolution. A plain number is the number of priorities. Other gate controllers get their configuration as it is written.
- **Precondition durations** of the `stepped` gate controller, such as `minTimeInStep`, can be written as `30s`, `5m`, `1h30m`, `2d` or `1d12h` as well as ISO 8601 (`PT5M`). They are converted to ISO 8601 before the configuration is compared and written.
- **`gateConfiguration`** belongs to the gate controller, which writes its progress into it (opened steps, approvals). It counts as unchanged while the stored configuration contains the declared values, so the progress is kept. When it differs, the declared configuration replaces the stored one, which can reset the progress. The write is conditional on the revision that was read, so a gate controller writing at the same moment is not overwritten.
- **Versions** are created in the order listed. A version is published by default and becomes the active version, so the last published version in the list is rolled out. `draft: true` creates a draft, which can still change and is updated when its modules or description differ. A published version is immutable: changing it fails with a hint to add the change as a new version, or to add `versions` to `recreateOn` (see Recreating). Modules count as unchanged while the stored modules contain the declared values.
- **Repository references**: a firmware or software entry of a module payload with a `versionSelector` is looked up in the tenant's repository, like a [device profile](#device-profiles) entry: `latest`, `latest-1` or `^1.6` follow the repository, and an exact version (`"20260528.1440"`, or `=nightly` for a version which is not semver) pins it. The selected version and its url are filled in (an explicit `url` is kept); `version` and `versionSelector` are mutually exclusive. A configuration entry with a `name` and no `url` gets the url of the configuration item with that name and `type`. Other entries are sent as written, e.g. a package with `version: latest` which the device's package manager installs.
  - References are resolved when a version is created and every time a draft is synced, so a draft follows the repository until it is published.
  - A published version is immutable and is never resolved again: it keeps what it was published with. When a selector now picks another version, the run says so (`software tedge: 1.7.0 is selected now (published with 1.6.0): add a new version to roll it out`) without changing or failing anything.
  - The section runs after the software, firmware and configuration sections, so versions can reference items the same manifest syncs.
- **`activeVersion`** is applied once the versions are created and updated, and before any version is deleted: a draft is published, and a published version is activated again (a rollback). So a run can roll back and delete the version it rolled back from. Publishing and activating reset the rollout clock.
- **Deleting**: a version with `state: absent` is deleted, except the active version, which fails until another version is active. `versions: {mode: exact, items: [...]}` also deletes the versions which are not listed, but keeps the active one. A deployment with `state: absent` is deleted with all its versions, and so is every deployment which is not listed when `deployments` has `mode: exact` (also one created in the UI or by another tool; an empty exact list deletes them all). The listed deployments are synced first. An absent entry may keep its other fields: they are ignored.
- The section runs after the repository sections and the device profiles, so modules can use items which the same manifest synced. The service user of [target tenants](#target-tenants) gets the `ROLE_DEPLOYMENT_DEPLOYMENTS_READ` and `ROLE_DEPLOYMENT_DEPLOYMENTS_ADMIN` roles. These roles exist in a tenant only once `deployment-admin-api` is subscribed to it, so list it under `microservices`: it is subscribed before the service users are created.
- When the API can not be reached (the tenant is not subscribed to `deployment-admin-api`, or the user lacks the roles), every deployment fails with a hint and the other sections still run.

## Example Output

```
📄 Manifest: tenant.yaml

  ✓ [tenantOptions] configuration/device.bootstrap.enabled (unchanged)
  ↻ [features] feature-branding (updated): enabled
  ✓ [microservices] advanced-software-mgmt (unchanged): already subscribed
  ✚ [software] tedge [arm64/apt] (created)
  ✚ [software] tedge [arm64/apt] 1.6.2~584+gd629c53 (created): tedge_1.6.2~584+gd629c53_arm64.deb
  ✓ [firmware] core-image-tedge-rpi4 (unchanged)
  ✚ [firmware] core-image-tedge-rpi4 20240115103000 (created): core-image-tedge-rpi4-20240115103000.rootfs.wic.bz2
  ✚ [configuration] mosquitto (mosquitto.conf) (created): mosquitto.conf
  ↻ [deviceProfiles] rpi4-base (updated)

──────────────────────────────────────────────────
Total: 9 item(s) (5 created, 2 unchanged, 2 updated)
⏱️  Total time: 14.2s
```

## Identifying Synced Items

Managed objects created by this tool carry a `c8y_TenantSync` fragment:

```json
{
  "c8y_TenantSync": {
    "tool": "tenant-sync",
    "syncedAt": "2026-06-10T10:30:00Z"
  }
}
```

The fragment is passed to the SDK upserts as an **annotation**: it is written on create and on every real update, but it is excluded from change detection and never triggers an update by itself. Re-applying an unchanged manifest therefore performs no writes: `syncedAt` records when the desired state last actually changed, not when the tool last ran.

```bash
# List everything managed by tenant-sync
c8y inventory list --query "has(c8y_TenantSync)"
```

## CI/CD Integration

The manifest is designed to live in git next to your artifacts and run from CI. In GitHub Actions, [setup-go-c8y-cli](https://github.com/reubenmiller/setup-go-c8y-cli) installs go-c8y-cli and the extension:

```yaml
# GitHub Actions example
jobs:
  sync-tenant:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6
      - uses: reubenmiller/setup-go-c8y-cli@main
        with:
          showTenant: false
          extensions: |
            reubenmiller/c8y-tenant-sync@v0.11.1
      - run: c8y tenant-sync run tenant.yaml
        env:
          C8Y_HOST: ${{ vars.C8Y_HOST }}
          C8Y_USER: ${{ secrets.C8Y_USER }}
          C8Y_PASSWORD: ${{ secrets.C8Y_PASSWORD }}
          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}
```

The **[GitHub Actions guide](docs/github-actions.md)** has a complete workflow: validation and a dry-run preview on pull requests, applying on `main` after an approval, a nightly drift check, several tenants, and encrypted manifests. The binary also runs on its own with the same `C8Y_*` variables, without go-c8y-cli. Add `--report` to keep a record of each run, see [Run reports](#run-reports).

### Moving from the microservice-deployer

The [microservice-deployer](https://github.com/Cumulocity-IoT/microservice-deployer) exits with a code per failure category and prints what it didn't deliver. tenant-sync has one exit code for every failure (see [Exit codes](#exit-codes)). The details are in the [JSON report](#run-reports), so a pipeline which branched on the exit code reads the report instead:

```sh
status=0
c8y tenant-sync run tenant.yaml --report report.json || status=$?

if [ -f report.json ]; then
  # Why the run was aborted, if it was
  jq -r '.error // empty' report.json
  # One line per failed item: tenant, section, item, detail, error
  jq -r '.results[] | select(.action == "failed") | [.tenant // "", .section, .item, .detail // "", .error // ""] | @tsv' report.json
fi
exit "$status"
```

`jq -e` turns a question about the report into an exit code, for example to fail only on download failures, or to check the overall status:

```sh
jq -e '[.results[] | select(.action == "failed" and .detail == "resolve source")] | length == 0' report.json > /dev/null
jq -e '.summary.status != "failed"' report.json > /dev/null
```

A report file is not written when the run stops before syncing, such as for an invalid manifest or a missing session, so check that the file exists before reading it (`--report -` always writes a report to stdout). Run `c8y tenant-sync validate` as its own step to tell these apart from sync failures.

#### Exit codes

| Code | Meaning |
|------|---------|
| `0` | Success. With `--fail-on-change`: no item was created, updated, deleted or planned |
| `1` | Error: invalid manifest, failed item, aborted run, report not written, run not confirmed, bad flags |
| `2` | Changes detected: only with `run --fail-on-change`, when the run finished without errors and at least one item was created, updated, deleted or planned (in a dry run: would be written or checked) |

Without `--fail-on-change`, tenant-sync never exits `2`. When items fail and items changed, the code is `1`: errors win.

Changed after v0.15.0: up to v0.15.0, `--fail-on-change` exited `1` when it detected changes. Pipelines which test for a non-zero code (`set -e`, `||`, a failing GitHub Actions step) behave as before; only a script which compares the code with `1` exactly needs a change.

Through go-c8y-cli, `2` is not unique: go-c8y-cli uses it for a cancelled command, a crash exits `2` too, and go-c8y-cli's own failures before the extension starts use codes from 100 (for example 101 for a user error and 102 for a missing session). Treat any code other than `0` and `2` as an error, and `2` as changes only when the report confirms it:

```sh
status=0
c8y tenant-sync run tenant.yaml --dry --fail-on-change --report - --noProgress > report.json || status=$?
if [ "$status" -eq 2 ] && jq -e '.summary.status == "success" and .summary.changes > 0' report.json > /dev/null; then
  echo "changes detected"
elif [ "$status" -ne 0 ]; then
  exit "$status"
fi
```

| Exit code | microservice-deployer category | In tenant-sync |
|-----------|--------------------------------|----------------|
| 2 | Download | A failed item in `microservices`, `applications` or `extensions` with `detail` `resolve source`; the `error` names the URL, repository or path. `validate --check-sources` finds most of them before the run. Exit code `2` of tenant-sync means "changes detected with `--fail-on-change`", not a download failure |
| 3 | Platform | A failed item with any other `detail`, such as `lookup`, `create extension`, `upload version 1.2.0` or `deploy web application` |
| 4 | Subscription | A failed item in `microservices` or `applications` with `detail` `subscribe` or `unsubscribe`. A subscription which only the owner tenant can change is `skipped`, not failed (see [Subscriptions](#subscriptions)) |
| 5 | Tenant lookup | The top-level `error` of the report, such as `no tenant found with domain "..."`, with `summary.status` `failed`. The run stops before it syncs the tenants, so their items are missing from `results` |
| 6 | Invalid input | The run stops before syncing, with the problems printed and no report. `validate` reports the same problems |
| 7 | Plugin install | A failed item in `applications` named `<application>/<extension>`, or `<application>/extensions` for the removal of unlisted extensions with `mode: exact` |
| 9 | Conflicting configuration | Rejected when the manifest is loaded, like invalid input |

The microservice-deployer's "Undelivered" summary is replaced by:

- the `❌ Failures:` list at the end of the console output, one line per failed item with its section and error,
- the failed items in `results` of the JSON report (`summary.counts.failed` counts them),
- the table of changed and failed items in the Markdown report, which GitHub Actions shows in the step summary.

#### Importing a microservice-deployer configuration

`import msd` writes a manifest from the variables of a microservice-deployer configuration, so existing Helm charts don't have to be converted by hand. It reads an env file (as `docker run --env-file` does), or the same variables from the environment when no `--env-file` is given:

```bash
c8y tenant-sync import msd --env-file credentials.env --output-file tenant.yaml
c8y tenant-sync run tenant.yaml --dry
```

| Variable | In the manifest |
|----------|-----------------|
| `MICROSERVICE_URLS_STRING`, `APP_URLS_STRING`, `UI_PLUGINS_URLS_STRING` | `microservices`, `applications` and `extensions`, named like the microservice-deployer names microservices: the filename without its extension and version (`oee-bundle-1.2.0.zip` is `oee-bundle`) |
| `RESOURCE_BASE_URL` | The source of each entry, relative to it: an http(s) server becomes the [named source](#http-sources) `resources`, a `https://api.github.com/repos/<owner>/<repo>/releases/latest` URL a GitHub source with the `*.zip` assets of the latest release, and a `file:///localfs/` file a local `path` (relative to the manifest) |
| `RESOURCE_USER`, `RESOURCE_PASSWORD` | `username: ${RESOURCE_USER}` and `passwordFrom: {env: RESOURCE_PASSWORD}` of the `resources` source: the credentials are not written to the manifest, so set both variables for the run |
| `UI_PLUGINS_TAGS`, `UI_PLUGINS_ROLLING_TAGS` | `extensions[].tags`: the tags of both lists (`latest` when `UI_PLUGINS_TAGS` doesn't name the extension). Every tag is moved to the version of the source, see [Rolling tags and rollbacks](#rolling-tags-and-rollbacks) |
| `UI_PLUGINS_AVAILABILITY` | `extensions[].availability` |
| `UI_PLUGINS_NO_WEBSDK_STABLE_TAG` | `extensions[].webSdkStableTag` (true unless the variable is `true`) |
| `UI_PLUGINS_INSTALLS` | `applications[].extensions`. An application which isn't in `APP_URLS_STRING` gets an entry without a source |
| `MANIFEST_OVERRIDES` | The [manifest overrides](#manifest-overrides) and the `key` of the microservices. A `name` renames the entry, with `renamedFrom` for a web application, and gets the key `<name>-key` as in the microservice-deployer. A list becomes [variants](#several-variants-of-one-microservice) with the same source, each renamed variant with its own `contextPath`. For web applications `name`, `key`, `contextPath` and `description` |

```sh
# credentials.env
RESOURCE_BASE_URL=https://artifacts.example.com/c8y/
RESOURCE_USER=ci
RESOURCE_PASSWORD=...
MICROSERVICE_URLS_STRING=sag/oee/10.17.0.0.40/kubernetes-images/oee-bundle.zip
MANIFEST_OVERRIDES={"oee-bundle": {"resources": {"memory": "4Gi"}}}
```

becomes:

```yaml
microservices:
  - name: oee-bundle
    source:
      http:
        from: resources
        path: sag/oee/10.17.0.0.40/kubernetes-images/oee-bundle.zip
        version: 10.17.0.0.40
    manifest:
      resources:
        memory: 4Gi
sources:
  resources:
    http:
      baseUrl: https://artifacts.example.com/c8y/
      username: ${RESOURCE_USER}
      passwordFrom:
        env: RESOURCE_PASSWORD
```

The microservice-deployer reads names and versions from the `cumulocity.json` of the downloaded zips, while the import downloads nothing. Everything which needs a review is printed as a warning and listed at the top of the manifest:

- **Names.** Web applications and extensions are named after their files too, so check them against the `name` in their `cumulocity.json`. A GitHub source is named after the repository.
- **Versions.** When a filename has no version, the version is taken from a folder named like a version (`10.17.0.0.40` above). Without either, set `version` on the http source, otherwise an existing binary is only replaced with `--replace`.
- **`SKIP_SUBSCRIPTION=true`** has no equivalent: every microservice with a source is subscribed to the target tenant.
- **Other variables** are reported with what replaces them: `RETRY_NUMBER` and `C8Y_SETTINGS_DEFAULTS_TIMEOUT` (`--retries` and `--timeout`), `WAITING_TIME` (`--wait`), `FORCE_UPLOAD` (`--replace`) and the deprecated key mappings (`key`). The tenant (`HOST_NAME`, `USERNAME`, `PASSWORD`) comes from the go-c8y-cli session and is not imported.

The manifest is validated before it is written, and `--force` overwrites an existing `--output-file`.

## Using tenant-sync with AI agents

AI coding agents, such as Claude Code, can configure and apply manifests for you. tenant-sync ships an agent skill which teaches them the safe loop: export or init, edit, validate, dry run, show you the changes, and apply only after your approval, with secrets kept out of the manifest. Install it as a Claude Code plugin from this repository:

```text
/plugin marketplace add reubenmiller/c8y-tenant-sync
/plugin install c8y-tenant-sync@c8y-tenant-sync
```

Or write the skill of your installed version with `c8y tenant-sync skill --output-dir .claude/skills` (use one of the two, not both).

The commands agents rely on are also useful in scripts: `validate -o json` (structured errors with a path and a hint), `run --report -` (the JSON report on stdout), `schema --list-sections` and `schema --section <name> -o text`, and the [exit codes](#exit-codes). The **[AI agents guide](docs/ai-agents.md)** describes them, the limits of the JSON output, and an example session.

## Architecture

```
┌──────────────────────────────┐
│ main.go + cmd_{run,init,     │  CLI: cobra commands
│ validate,schema}.go          │
│ runtime.go                   │  c8y session / runtime context
└──────┬───────────────────────┘
       │
┌──────────────┐    ┌──────────────┐
│ manifest.go  │    │  sources.go  │  local dirs, URLs, GitHub releases
└──────┬───────┘    └──────┬───────┘
       │                   │
┌──────────────────────────────────┐
│             sync.go              │  orchestrator, ordering, reporting
│  sync_child_tenants.go           │  child tenant provisioning
│  sync_tenant.go    (options,     │
│                     features,    │
│                     apps)        │
│  sync_users.go     (global roles,│
│                     users, role  │
│                     assignments) │
│  sync_inventory_roles.go         │  inventory roles + assignments
│  sync_login_options.go + oidc.go │  login options, SSO discovery
│  sync_software.go  + parser.go   │  package filename parsing
│  sync_firmware.go  + firmware.go │  OS image filename parsing
│  sync_configuration.go           │
│  sync_smartrest.go               │  exported collection JSON files
│  sync_digitaltwin.go             │  DTM property/asset definitions
│  sync_smartfunctions.go          │  Data Preparation rule packages
│  sync_certificates.go            │  trust store + revocation lists
│  sync_profiles.go                │  resolves references to binary URLs
│  sync_deployment_manager.go      │  deployments + versions (preview)
└──────────────┬───────────────────┘
               │
        ┌────────────┐
        │  go-c8y SDK│  Repository.{Software,Firmware,Configuration},
        └────────────┘  Tenants.Options, Features, Applications, UIPlugins,
                        Users, UserGroups, UserRoles,
                        InventoryRoles, DevicePermissions, LoginOptions,
                        SmartRestTemplates, TrustedCertificates,
                        ManagedObjects
```

## Development

```bash
# Build the binary into the extension folder and install the folder as a local extension
go build -o bin/c8y-tenant-sync .
c8y extensions install .
c8y tenant-sync --help

# Run the tests, and check the extension for problems
go test ./...
c8y extensions validate . --strict

# Regenerate the manifest schema after changing the Go types
go run . schema --output-file tenant.schema.json
```

### Releasing

Push a `v*` tag. The [release workflow](.github/workflows/release.yml) runs the tests, validates the extension, and publishes the release archives (`c8y-tenant-sync_<version>_<os>_<arch>.tar.gz`/`.zip` with `checksums.txt`) with [GoReleaser](https://goreleaser.com). `c8y extensions install` picks the archive for the user's platform.

```bash
git tag v0.1.0
git push origin v0.1.0
```

## Future Enhancements

- Section-wide exact mode: delete whole objects (users, global roles, device groups) which the manifest doesn't list
- Checksums/signatures for artifact integrity
- Additional sources (S3, OCI registries, GitLab releases)
- Watch mode for continuous reconciliation
