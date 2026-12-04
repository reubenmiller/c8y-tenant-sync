# Proposal: an agent-friendly tenant-sync

Status: implemented (revised after two reviews, see [Review decisions](#review-decisions))

## Summary

An AI agent can already drive tenant-sync through a shell, but it has to scrape human output, guess what an exit code means, and read a 224 KB README or a 126 KB JSON schema to learn one section. This proposal adds three things, each useful on its own:

1. **An agent skill shipped in the repository** (a Claude Code plugin), also printable and installable from the binary, which teaches the loop export or init, edit, validate, dry run, show the user, apply, and the safety rules around it.
2. **Machine-readable output**: `validate -o json`, `run --report -` (JSON report on stdout, human output on stderr), a `delete` marker on report results, and a distinct exit code for "changes detected".
3. **The schema in small pieces**: `schema --list-sections`, `schema --section <path>` (a self-contained sub-schema) and `-o text` (a compact field summary with an example).

Out of scope: plan or apply files, an MCP server, commands which edit manifests, resolving target tenants in a dry run (`run --dry --resolve-targets`, a possible follow-up).

The work is split into three packages (A, B, C) which touch disjoint files. B is fully independent. C uses one symbol added by A (`registerCommand`, see [Package A](#package-a-json-output-and-exit-codes)) and its consistency test checks flags added by A and B, so C is verified last.

## CLI surface

### `validate -o json`

New flag on `validate`:

| Flag | Values | Default | Description |
|------|--------|---------|-------------|
| `-o`, `--output` | `text`, `json` | `text` | Output format. `json` writes one JSON document to stdout and nothing else |

`-o` reaches the binary unchanged: the extension declares no commands, so c8y passes every argument after `tenant-sync` through (see the comment in `extension.yaml`; checked: `c8y tenant-sync schema -o json` gives the binary's own error today). Like `--progress` and `--noProgress`, `-o` must come after `tenant-sync`. The binary does not read `C8Y_SETTINGS_DEFAULTS_OUTPUT`.

With `-o json`, the command prints exactly one JSON object to stdout, also when the manifest is invalid or cannot be read. Nothing else is printed to stdout, and the `Error:` line on stderr is suppressed (the error is in the JSON). The exit code is `0` when `valid` is true and `1` otherwise.

Flag and usage errors (unknown flag, `-o yaml`, too many arguments) are found by cobra before `RunE`: they stay a plain `Error:` line on stderr with exit `1` and no JSON. An agent which gets exit `1` and empty stdout from `validate -o json` has called the command wrongly.

Valid manifest:

```json
{
  "formatVersion": 1,
  "valid": true,
  "manifests": ["tenant.yaml"],
  "includes": ["common/base.yaml"],
  "sections": {
    "tenantOptions": 2,
    "software": 3
  },
  "errors": [],
  "warnings": [
    {
      "code": "warning",
      "path": "applications[1]",
      "section": "applications",
      "message": "extension \"my-widget\" is not in the extensions section"
    }
  ]
}
```

`sections` lists each top-level key which is set in the merged manifest, with its item count (`1` for a single object such as `loginOptions`). Keys which are not set are left out, so an agent reads `sections` as "what this manifest manages".

Invalid manifest (unknown field, from the YAML decoder):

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
      "line": 14,
      "path": "software[1].sourcee",
      "section": "software",
      "message": "field sourcee not found in type main.SoftwareSpec",
      "hint": "did you mean \"source\"? Valid fields: name, url, namePrefix, type, typeMap, version, source",
      "schema": "c8y tenant-sync schema --section software -o text"
    }
  ],
  "warnings": []
}
```

(The field list in `hint` is generated from the type at run time; the sample is the real `SoftwareSpec` field set from `manifest.go`.)

Invalid manifest (semantic rule from `Manifest.Validate`):

```json
{
  "code": "invalid",
  "file": "tenant.yaml",
  "path": "retentionRules[0]",
  "section": "retentionRules",
  "message": "maximumAge must be at least 1 (days)",
  "schema": "c8y tenant-sync schema --section retentionRules -o text"
}
```

With `--check-sources`, a `sources` array is added, and every failed source is also an entry in `errors` (code `source`), so `valid` is false when a source fails, matching the exit code of the text mode:

```json
"sources": [
  {"path": "software[0]", "ok": true, "files": 2},
  {"path": "extensions[0]", "ok": true, "files": 1, "detail": "my-widget 1.2.0 (context path my-widget)"},
  {"path": "firmware[0]", "ok": false, "error": "no release of owner/repo matches \"*.bin\""},
  {"path": "applications[0]", "ok": true, "skipped": "cloned from the parent tenant during the sync (not checked)"}
]
```

Field reference of an error or warning entry (only `code` and `message` are always set):

| Field | Description |
|-------|-------------|
| `code` | `syntax` (YAML syntax), `unknown_field`, `type` (wrong YAML type or value), `invalid` (a validation rule), `source` (`--check-sources`), `load` (file not found, download failed, sops, include cycle, anything else), `warning` (entries of `warnings`) |
| `file` | The manifest file the problem is in, as a display name: relative to the first manifest's directory (like `includes`), `name!path` for a file inside a bundle, the URL for a remote manifest, `-` for stdin. It names the file for a human; it is not guaranteed to be a path an agent can open from its working directory. Empty for problems found after the manifests are merged (see below) |
| `line` | Line in `file`, when the YAML decoder reports it. For problems inside a list or mapping with a custom decoder (`alarmMapping`, managed lists, `applications[].extensions`, `include`) it is the line of the enclosing node, not of the bad key |
| `path` | Path in the manifest, such as `software[1].source`. For `invalid` and `warning`, taken from the message. For `unknown_field` and `type`, looked up from the line in the text the decoder parsed. Always empty for `syntax` (nothing could be parsed). Empty when the message has no path prefix (for example `wait.timeout must be ...` has the path `wait.timeout`, but a bare sentence has none). Entries named by a key use a quoted selector, such as `microservices "my-ms"`; the path is not a strict JSON path |
| `section` | First segment of `path`, when it is a top-level section |
| `message` | The problem, without the path prefix |
| `hint` | A suggestion, currently for unknown fields (closest field name and the valid fields of that type) |
| `schema` | The command which documents the section |

Known limits, documented in the skill and in `docs/ai-agents.md`:

- Decode errors and rule errors are found in separate passes. A manifest with a decode error reports only decode errors; after they are fixed, rule errors can appear. The agent must not read the second round as caused by its fix.
- The load stops at the first file which fails, so with includes, run `validate` again after each fix.
- A fatal decode error (for example a bad `include` entry, an invalid alarm severity or quantity) stops the decoder and drops the type errors it had collected before. The `errors` list can then be partial.
- Problems found after the merge (`validateMerged`, source references, the warnings) index the merged lists. With more than one manifest or any include, their `file` is empty and the index in `path` counts entries of the merged list, not of one file.
- A `${VAR}` value which contains newlines shifts line numbers after it.

### `run --report -`

`--report -` writes the report to stdout. The format is JSON unless `--report-format markdown` is given (`-` has no extension). It can be combined with file reports. Only one `-` is allowed.

When a `-` report is requested, everything the run prints for humans (banner, progress, summary, the secrets notice) goes to stderr instead of stdout, so stdout holds only the report. The live progress view already draws on stderr. Redaction applies to both streams as today, and the report is built through the redactor as today.

```sh
c8y tenant-sync run tenant.yaml --dry --fail-on-change --report - --noProgress > report.json
echo $?   # 0: nothing to write or check, 2: the run would write or check at least one item, 1 or other: error
```

**Early failures.** For `-` only, a run which stops before syncing (invalid manifest, missing session, run not confirmed, any error after flag parsing) still writes one JSON document to stdout, so stdout is never empty after flag parsing:

```json
{
  "formatVersion": 1,
  "toolVersion": "1.2.3",
  "manifest": "tenant.yaml",
  "dryRun": true,
  "error": "tenant.yaml: invalid manifest:\n  - retentionRules[0]: maximumAge must be at least 1 (days)",
  "summary": {"status": "failed", "total": 0, "changes": 0, "counts": {}},
  "results": []
}
```

The `error` text is passed through the redactor. File reports keep their documented behavior (nothing is written when the run stops before syncing). For structured manifest errors the skill still runs `validate -o json` first.

**Report fields added** (additive, report `formatVersion` 1):

| Field | Description |
|-------|-------------|
| `formatVersion` | Shape version of the report. Starts at `1`; bumped only for a breaking change |
| `results[].delete` | `true` when the result deletes or removes something, or would in a dry run: `deleted` results, and `planned` results which plan a delete (`delete if it exists`, `delete: not listed, mode exact`, `delete (with all its versions)`, `delete and create again ...`, `remove the installed extensions which are not listed (mode exact)` and the like) |

`delete` is set in one place, `Syncer.record` (`sync.go`), by `isDeleteResult(action, detail)`: action `deleted`, or action `planned` with a detail which starts with `delete`, `remove`, `mode exact: delete`, or contains `delete` as a word. A table test lists every planned-delete detail used in the code today (from `grep -n 'ActionPlanned' sync_*.go alarm_mapping.go`) and a few non-delete details, so a new record site with another wording shows up as a failing case only if it is added to the table; the detail strings are the contract.

### Exit codes

| Code | Meaning | Commands |
|------|---------|----------|
| `0` | Success. For `run --fail-on-change`: no item was created, updated, deleted or planned | all |
| `1` | Error: invalid manifest, failed item, aborted run, failed report write, run not confirmed, bad flags | all |
| `2` | Changes detected: `run --fail-on-change` finished without errors, and at least one item was created, updated, deleted or planned | `run` with `--fail-on-change` only |

Compatibility:

- `0` keeps its meaning everywhere, and every error tenant-sync itself returns stays `1`.
- Without `--fail-on-change` tenant-sync returns no `2`, so pipelines which do not use the flag see no change at all.
- With `--fail-on-change`, drift changes from `1` to `2`. Pipelines which test for non-zero (`set -e`, `||`, GitHub Actions step failure, `if ! c8y ...`) behave as before. Only a script which compares the code with `1` exactly would change behavior; the README documented `1` for this case, so the README gets a short "Changed in" note.
- When items fail and items changed, the code is `1` (errors win), as today the failure check runs before the change check. A failed report write also wins over `2` (see `cmd_run.go` below).
- go-c8y-cli v2.58 and later pass the extension's exit code through (`extensionExitError` in `pkg/cmd/root/extension_exec.go`).

`2` is not unique when called through c8y, so it is a signal, not proof:

- go-c8y-cli uses `2` for its own `ExitCancel` (`pkg/cmderrors`), and its own failures before the extension starts use codes from 100 (for example 101 user error, 102 no session).
- A Go panic exits `2`. The sync runs concurrent workers, so a `recover` in `main` cannot catch every panic.

Rule for agents and scripts (in the skill, `docs/ai-agents.md` and the README): any code other than `0` and `2` is an error. Treat `2` as "changes" only when stdout parses as a report with `summary.status == "success"` and `summary.changes > 0`; otherwise treat it as an error and read stderr. In the README migration table, the microservice-deployer's code `2` row gets a note that `2` from tenant-sync means "changes detected with `--fail-on-change`".

### What a dry run compares

A dry run records every write as `planned`. Only seven sections read the tenant in a dry run and compare (`dryRunReadsTenant` in `cmd_run.go`): `alarmMapping`, `smartGroups`, `loginOptions`, `inventoryRoles`, `users`, `globalRoleAssignments`, `deploymentManager`. They can report `unchanged`. Every other section, including `software`, `firmware`, `microservices`, `applications` and `tenantOptions`, lists the work it would do or check as `planned` without reading the tenant, on every dry run, also right after a successful apply.

So `run --dry --fail-on-change` exits `2` for almost any non-empty manifest. `2` from a dry run means "the run would write or check at least one item", not "the tenant differs". The skill carries this as a table, and verifies an apply through the apply report, not a second dry run.

The dry run also does not resolve target tenants: `dryRunTargets` (`sync_targets.go`) makes no API calls and records labels such as `all child tenants`, `tenants matching domain=...` or the raw `targets.tenants` entries. An empty `tenant` means the session tenant, whose host is in the report's `host`.

### `schema` sections

New flags on `schema` (the plain `schema` and `schema --output-file` output stays byte-identical):

| Flag | Description |
|------|-------------|
| `--list-sections` | List the top-level manifest keys with type and one-line description |
| `--section <path>` | Print the schema of one section or field: `software`, `software.source`, `targets.credentials`, `alarmMapping.type`. Arrays and managed lists are stepped into automatically |
| `-o`, `--output` | `json` or `text`. Default: `text` for `--list-sections`, `json` for `--section`. Without `--list-sections` or `--section`, `-o text` is an error (`-o text needs --list-sections or --section`) and `-o json` gives the full schema as today |
| `--output-file` | Unchanged; also applies to the new modes |

`--list-sections` and `--section` are mutually exclusive. An unknown section or field is an error which lists the valid names at that level. An invalid `-o` value is an error naming `json` and `text`.

`schema --list-sections` (descriptions are the first sentence of the real property descriptions; the samples below are copied from the generated schema at implementation time, not invented):

```
SECTION                     TYPE    RUN  DESCRIPTION
include                     list         <first sentence of the include description>
sources                     object       <...>
targets                     object       <...>
tenantOptions               list    yes  <...>
software                    list    yes  Software packages to sync into the software repository
alarmMapping                list    yes  <...>
...
```

`TYPE` is `list` for arrays and for managed lists (`ManagedListOf*`, which accept a list or `{mode, items}`), `object` for objects and maps, otherwise the scalar type. `RUN` marks the names accepted by `run --only` (`SectionOrder`).

`schema --list-sections -o json`:

```json
[
  {"name": "software", "type": "list", "item": "SoftwareSpec", "managedList": false, "runSection": true, "hasExample": true, "description": "Software packages to sync into the software repository"}
]
```

`schema --section software` prints a self-contained JSON schema: the property's schema at the root plus only the `$defs` it references, transitively. `$ref` values stay `#/$defs/<Name>`, so the document compiles on its own. It has no `$id`: draft 2020-12 forbids a non-empty fragment in `$id`, and the metaschema check of `santhosh-tekuri/jsonschema` would reject it. The origin goes into `$comment`:

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$comment": "Section software of https://raw.githubusercontent.com/reubenmiller/c8y-tenant-sync/main/tenant.schema.json (#/properties/software)",
  "title": "software",
  "description": "...",
  "type": "array",
  "items": {"$ref": "#/$defs/SoftwareSpec"},
  "$defs": {
    "SoftwareSpec": {"...": "..."},
    "Source": {"...": "..."},
    "GitHubSource": {"...": "..."}
  }
}
```

`schema --section software -o text` prints the compact summary: fields, types, required, enums, defaults, the one-of rules, the nested object types once each (to depth 3), and an example from the embedded `tenant.example.yaml`. Sketch (field names from `manifest.go`; descriptions come from the schema at run time):

```
software: list of SoftwareSpec
  Software packages to sync into the software repository.

SoftwareSpec
  Rules: exactly one of [source] | [name, version] (without source)
  name          string                 <description>
  version       string                 <description>
  url           string                 <description>
  namePrefix    string                 <description>
  type          string                 <description>
  typeMap       map of string          <description>
  source        Source                 <description>

Source
  Rules: exactly one of [path] | [url] | [github] | [http] | [cloudsmith] | [parent]
  path          string                 <description>
  github        GitHubSource           <description>
  parent        ...                    Web applications only. <description>
  ...

GitHubSource
  repo          string  required       <description>
  ...

Example (tenant.example.yaml):
  software:
    # <comments from the example file are kept>
    - source:
        github:
          ...
    - ...
  ... 42 more lines (c8y tenant-sync init --full shows the whole file)

More: c8y tenant-sync schema --section software (JSON schema)
```

Rendering rules:

- **Managed lists** (`ManagedListOf*`: `oneOf [array, {mode, items}]`) render as `list of AlarmMappingSpec, or {mode: additive|exact, items: [...]}`, and path resolution steps into the array alternative's `items` (`alarmMapping.type`, `users.globalRoles`).
- **One-of rules** are rendered from each `oneOf`/`anyOf` alternative's `required` list plus its exclusions in `not.required` and `not.anyOf[].required`: `Rules: exactly one of [source] | [name, version] (without source, versionPattern)`. This is the real shape of `Source`, `SoftwareSpec` and `FirmwareSpec` in `tenant.schema.json` (`FirmwareSpec` excludes `versionPattern` on the explicit branch).
- **Inline `oneOf` with types** (string or object, as in `ApplicationExtensionSpec`) render as `string or ApplicationExtension`.
- **Fields valid only in one context** keep their description; `Source.parent` is rendered with its "Web applications only" description (from the schema), so an agent does not use it for software or firmware.

**Example extraction**:

- Parse `manifestTemplate` (already embedded by `cmd_init.go`, read-only use) into a `yaml.Node`, find the top-level key and print the whole section with comments, so all variants are shown (for `firmware`: the local build directory, the GitHub entry with its `linkOnly: true` default note, and the explicit `url` entry).
- Cap at 80 lines, then `... N more lines (c8y tenant-sync init --full shows the whole file)`. The text output stays under 16 KB.
- For a dotted path, print each matching sub-node from every list item, deduplicated by rendered text, under the same cap.
- When the section is not an active key (`include`, `targets`, `tenants`, `sources`, `requests` are commented out in `tenant.example.yaml`), take the contiguous comment block which starts with `# <key>:` at column 0 and strip the `# ` prefix. The block ends at the first line which is not a comment.
- Sections without an example (`globalRoleAssignments`, `deploymentManager` and `sops` today) print `Example: none in tenant.example.yaml`. The skill's `patterns.md` covers `targets` and `include` so the riskiest sections always have an example.
- Cached once per process.

### `skill`

New command (package C):

| Command | Description |
|---------|-------------|
| `skill` | Print the embedded `SKILL.md` to stdout |
| `skill --output-dir DIR` | Write every file of the skill to `DIR/c8y-tenant-sync/` (`SKILL.md`, `reference.md`, `patterns.md`), for example `--output-dir .claude/skills` or `~/.claude/skills`, and print the directory written. Refuses to overwrite existing files unless `--force` |

The skill directory is embedded with `go:embed`, so the skill always matches the binary's flags. `docs/ai-agents.md` says to use either the plugin or `skill --output-dir`, not both, as both would give two skills with the same purpose.

## How validation errors get structured

What is realistically available today (checked against the binary):

- **YAML decode errors** (`yaml.v3`): `*yaml.TypeError` with one string per problem, `line N: field X not found in type main.T` or `line N: cannot unmarshal !!str ...`. Syntax errors are plain errors formatted `yaml: line N: ...`. They are wrapped as `failed to parse manifest: %w` and then by `label()` with the file name (`include.go`).
- **Custom unmarshalers re-decode a sub-node**: `ManagedList.UnmarshalYAML` (`managed_list.go`), `ApplicationExtensionSpec.UnmarshalYAML` (`manifest.go`) and `IncludeSpec` (`include.go`) decode `nodeYAML(node)`. Their inner lines are relative to the sub-node, and the text nests: `line 3: ... line 4: field bogus not found in type main.AlarmMappingSpec` for a key at file line 6. The inner line must not be trusted.
- **Plain decode errors**: `IncludeSpec` (`line 2: field file not found in type include (...)`), `AlarmSeverity` and `Quantity` return plain errors which stop the decoder. They are not `*yaml.TypeError`.
- **Validation rules** (`Manifest.Validate`, `validateMerged`, `expandManifest`, `validateSourceRefs` in `http_source.go`): a `[]string` joined into `invalid manifest:\n  - a\n  - b` at four sites. Almost every entry starts with a path such as `tenantOptions[0]`, `applications[1].renamedFrom[0]`, `certificateAuthority.enabled is required` or `microservices "name"`.
- **Everything else** (file not found, download, sops, include cycle, remote commands): a plain error.

The design:

1. New types in `validation_errors.go`:

   ```go
   // ManifestError is the list of problems of a manifest. Its Error text is
   // the same as before ("invalid manifest:\n  - ..."), so existing output and
   // tests are unchanged
   type ManifestError struct {
       Problems []string
   }

   // manifestFileError names the file an error is in (label() in include.go).
   // Source is the text the decoder parsed (expanded and decrypted). It is
   // used only for the line-to-path lookup and never printed: it can hold
   // expanded secrets
   type manifestFileError struct {
       File   string // display name
       Source []byte
       Err    error
   }
   ```

   The four `fmt.Errorf("invalid manifest:\n  - %s", ...)` calls (`manifest.go` x3, `http_source.go` x1) return `&ManifestError{Problems: errs}`. `label()` in `include.go` returns `&manifestFileError{File: l.displayPath(abs), Source: <parsed text>, Err: err}` with the same `Error()` text (`<file>: <err>`) and `Unwrap()`. The unlabelled root case (`isRoot && !l.labelRoot`) also returns a `manifestFileError` whose `Error()` is the bare inner text, so the root's parsed text is available too. The included-file read error (`"%s (included by %s): %w"`, `include.go`) is wrapped in a `manifestFileError` with the including file as `File` and no `Source`.

2. The local `plain` types are renamed so hints work and messages read better: `managedListFields[T]` in `managed_list.go` and `applicationExtensionFields` in `manifest.go`. No test depends on the old names. `fieldsOfType` also maps a `ManagedList` name to `{mode, items}`.

3. `structureErrors(err error, manifests []string, merged bool) []ValidationProblem` in `validation_errors.go`:
   - Finds the file and its parsed text with `errors.As(err, *manifestFileError)`.
   - `*ManifestError`: one entry per problem, code `invalid`. The path is split off with `^(PATH)(?::\s+(.*)|\s+(is required.*))$`, where `PATH` is `[A-Za-z][A-Za-z0-9]*(?:\[\d+\]|\.[A-Za-z][A-Za-z0-9]*|\s"[^"]*")*`; the message is whichever group matched. No lookahead (RE2 has none). When it does not match, the whole text is the message and `path` is empty.
   - `*yaml.TypeError`: one entry per string, classified like the text fallback below.
   - **Text fallback**, applied to each `*yaml.TypeError` string and to the innermost message of any other error: if the text has nested `line N: ... line M: ...`, the outer `N` is the anchor and `M` is ignored. `line (\d+): field (\S+) not found in type (.+)` is `unknown_field`; any other `line (\d+): ...` is `type`; `yaml: line (\d+): ...` is `syntax`.
   - Otherwise one entry with code `load` and the error text.
   - Problems from the merged manifest (`validateMerged`, `validateSourceRefs`) get `file` only when there is exactly one root manifest and no include; otherwise `file` is empty.
   - `section` is the first path segment when it is a top-level manifest key.
   - `schema` is `c8y tenant-sync schema --section <section> -o text` when `section` is set.

4. **Path from a line** (`unknown_field`, `type`): parse `Source` (the in-memory text from the error, never a re-read of `file`) as a `yaml.Node`. For a plain line, return the path of the deepest mapping key or sequence item on that line (`software[1].sourcee`). For an anchored nested error, find the node at line `N`, then search its subtree for a mapping key equal to the unknown field name at or after line `N`, and return its path. When several keys share a line (flow style), pick the key named in the message. This works for local, stdin, URL, bundle and sops manifests alike. On any failure `path` stays empty. `syntax` errors always have an empty `path`.

5. **Hint for unknown fields**: `fieldsOfType(name string) []string` walks the `Manifest` type with `reflect` once (cached), maps each struct type name (including the renamed local types) to its `yaml` tag names, and the hint is the closest name by edit distance (at most 2 edits, or a shared prefix of 4 characters) plus the valid field list. A small `editDistance` function lives in the same file.

6. **Warnings** (`UserWarnings`, `ExtensionReferenceWarnings`) are parsed with the same path splitter into `{code: "warning", path, section, message}`. They come from the merged manifest, so `file` follows the merged rule above.

7. `runValidate` is refactored to build a `validateResult` (sections, includes, warnings, sources, errors) first and then render it as text (unchanged output) or JSON. A load error in JSON mode still produces a document with `valid: false`. The `Source` text never reaches either output.

## Schema section extraction

`GenerateSchema()` is split into `reflectSchema() *jsonschema.Schema` (the typed invopop schema with ordered `Properties` and `Definitions`) and the existing marshalling, so the full schema stays byte-identical. The section code works on the typed schema:

- **Resolve a path**: start at the root properties. For each segment, dereference `$ref` (`#/$defs/Name` to `Definitions[Name]`), step into `items` for arrays, into the array alternative's `items` for managed lists (`oneOf [array, {mode, items}]`), and into `additionalProperties` for maps; then look the segment up in `Properties`, and also in the `properties` of each `oneOf` and `anyOf` alternative (for types such as `ApplicationExtensionSpec`). Unknown segment: error with the valid names.
- **Collect `$defs`**: walk the resolved node (properties, items, additionalProperties, oneOf, anyOf, allOf, not) and every referenced definition transitively, with a visited set. Marshal a new `jsonschema.Schema` whose root is a copy of the resolved node plus `Version`, `Comments` (origin), `Title` and the pruned `Definitions`. No `ID`.
- **Text summary**: as described under [schema sections](#schema-sections).
- **Example**: as described under [schema sections](#schema-sections).
- **List**: iterate the ordered root `Properties`; type as above; `runSection` from `SectionOrder`; `hasExample` from the example lookup (active key or comment block).

## Skill and plugin packaging

Layout (all new, package C):

```
.claude-plugin/
  marketplace.json                      # this repo as a Claude Code marketplace
plugins/
  c8y-tenant-sync/
    .claude-plugin/
      plugin.json                       # the plugin
    skills/
      c8y-tenant-sync/
        SKILL.md                        # the skill (under about 150 lines)
        reference.md                    # output fields, exit codes, dry run table
        patterns.md                     # asset patterns with YAML snippets
cmd_skill.go                            # skill command, go:embed of the skill directory
cmd_skill_test.go
docs/ai-agents.md                       # human guide for agent use
```

The marketplace `source` is `./plugins/c8y-tenant-sync`, so only that folder is copied when the plugin is installed. Every link from the skill files to anything outside the skill directory (README, `docs/github-actions.md`, `docs/sops.md`) is an absolute GitHub URL; links between `SKILL.md`, `reference.md` and `patterns.md` are relative.

`.claude-plugin/marketplace.json`:

```json
{
  "$schema": "https://anthropic.com/claude-code/marketplace.schema.json",
  "name": "c8y-tenant-sync",
  "owner": {"name": "Reuben Miller"},
  "description": "Agent skills for c8y tenant-sync, the declarative Cumulocity tenant sync extension of go-c8y-cli",
  "plugins": [
    {
      "name": "c8y-tenant-sync",
      "source": "./plugins/c8y-tenant-sync",
      "description": "Configure and apply c8y tenant-sync manifests to keep Cumulocity tenants up to date with software, firmware, microservices, extensions and settings, with validation, dry runs and safety rules"
    }
  ]
}
```

`plugins/c8y-tenant-sync/.claude-plugin/plugin.json`:

```json
{
  "name": "c8y-tenant-sync",
  "description": "Configure and apply c8y tenant-sync manifests to keep Cumulocity tenants up to date",
  "author": {"name": "Reuben Miller"},
  "homepage": "https://github.com/reubenmiller/c8y-tenant-sync",
  "repository": "https://github.com/reubenmiller/c8y-tenant-sync",
  "license": "MIT",
  "keywords": ["cumulocity", "c8y", "gitops", "tenant", "go-c8y-cli"]
}
```

(The license value is checked against `LICENSE` when implementing.) No `version` field: Claude Code then identifies plugin updates by the repository commit, so the plugin follows the default branch. `docs/ai-agents.md` says so and tells users who want a fixed version to pin with `skill --output-dir` from a released binary.

Install in Claude Code:

```
/plugin marketplace add reubenmiller/c8y-tenant-sync
/plugin install c8y-tenant-sync@c8y-tenant-sync
```

Or without the plugin system: `c8y tenant-sync skill --output-dir .claude/skills`. Use one of the two.

### SKILL.md outline

Front matter:

```yaml
---
name: c8y-tenant-sync
description: Configure and apply c8y tenant-sync manifests (tenant.yaml) to keep Cumulocity tenants up to date with external assets such as software and firmware from GitHub releases or URLs, microservices, UI extensions, tenant options, users and roles. Use when creating, editing, validating, previewing or applying a tenant-sync manifest with "c8y tenant-sync", running a drift check, setting up GitOps for a Cumulocity tenant, or rolling a manifest out to child tenants.
---
```

Body of `SKILL.md` (target: under about 150 lines, US English, sentence-case headings, no em-dashes, "Cumulocity" in full):

1. **What tenant-sync is** (3 lines): a go-c8y-cli extension which applies a declarative YAML manifest idempotently to one or more Cumulocity tenants, using the active c8y session.
2. **Before you start**
   - Check the extension: `c8y tenant-sync --version`, and that `c8y tenant-sync schema --list-sections` works (otherwise ask the user to update: `c8y extensions update tenant-sync`).
   - Session: check it with `c8y sessions get` (or the session tool of the c8y MCP server) and tell the user which tenant it points at. Agent shells usually do not inherit `set-session`. If there is no session, ask the user which one to use, then call `c8y --session <name> tenant-sync ...` (a global flag, before `tenant-sync`) or have the user export `C8Y_SESSION`. Never pick a session yourself. A dry run of list-only sections does not contact the tenant and so does not prove the session works; `c8y currenttenant get` does.
   - `init`, `validate`, `schema` and `skill` do not contact Cumulocity (`validate` may download URL manifests, remote includes and bundles, and `--check-sources` calls GitHub). `export` and `run` talk to the tenant.
   - Discovery order: `c8y tenant-sync <command> --help` and `--examples`, then `schema --list-sections` and `schema --section <name> -o text`. For prose, use the README of the installed extension (folder from `c8y extensions list`) or its GitHub URL, and read only the matching `###` section; never the whole README or `tenant.schema.json`.
3. **Safety rules** (a short numbered list, stated as hard rules):
   1. Always validate, then dry run, before any apply. Show the user the dry run summary and get an explicit yes before running without `--dry`.
   2. Never put secrets in a manifest. Use `valueFrom: {env: NAME}` or `valueFrom: {generate: ...}` for tenant options, `passwordFrom` for user and child tenant passwords, `tokenFrom: {env: ...}` for GitHub tokens, `${NAME}` environment references, or a sops-encrypted manifest. Never ask the user to paste a secret into the chat: ask them to export the variable in the shell or session the agent uses, or to use sops. Never print secret values or the `*.secrets.yaml` file.
   3. These need the user's explicit approval for this run: `--replace`, `--all-children`, `--target`, `--target-selector`, `--ignore-targets`, adding or changing a `targets` or `tenants` section, adding or changing `hooks` or `commands` (they run `sh -c` locally on apply), and `--allow-remote-commands`.
   4. Target tenants: the dry run shows the selection, not the tenants (it makes no API calls for targets). Before asking for approval, state the selection (flags and `targets.*`) and, where possible, list the real tenants with a read-only command such as `c8y tenants list` or the c8y MCP read tool. An empty `tenant` in the report is the session tenant (`host`).
   5. A run from an agent's shell usually has no terminal, so tenant-sync does not prompt. The agent is the confirmation. After the user's yes, add `--force` to the apply so it never blocks on a prompt when the harness allocates a terminal.
   6. Deletions: before the dry run, scan the manifest change for `state: absent` and `mode: exact`. In the report, call out to the user item by item every result with `delete: true`.
   7. Do not edit `manifest.enc.yaml` or other sops-encrypted files directly; use `sops edit` only if the user asks.
4. **The loop**
   1. Start: an existing manifest; or `c8y tenant-sync export --only <sections> --output-file tenant.yaml` to describe the current tenant; or `c8y tenant-sync init` for a skeleton (it also creates a packages folder and edits `.gitignore`). Never apply `init --full`: it is the annotated example with active users, roles and more.
   2. Learn the section you need: `schema --section <name> -o text`, and `--section <name>.<field>` for detail.
   3. Edit the manifest. Keep the `# yaml-language-server: $schema=...` line.
   4. `c8y tenant-sync validate tenant.yaml -o json`. Fix every entry of `errors` (use `path`, `hint` and the `schema` command) and repeat until `valid` is true. Rule errors can appear only after decode errors are fixed, and the load stops at the first failing file. Add `--check-sources` to check that GitHub releases, URLs and local paths resolve.
   5. Dry run, scoped to the edited sections: `c8y tenant-sync run tenant.yaml --only <sections> --dry --fail-on-change --report - --noProgress > dry.json`. Exit `0`: nothing to write or check; `2`: the run would write or check at least one item (confirm with `summary`); anything else: error, read `error` in the report and stderr.
   6. Show the user: query the report, do not print it whole (`jq '{summary, changes: [.results[] | select(.action != "unchanged")]}' dry.json`; without jq, read `summary` first). Group by tenant and section; flag `delete: true`; explain that `planned` means "would be applied or checked" and which sections only list (table in `reference.md`).
   7. Apply after approval: `c8y tenant-sync run tenant.yaml --only <sections> --force --report run.json --noProgress`, to a file (a long apply can outlast the agent's command timeout; run it in the background if the harness allows, then read the file). Check that `dryRun` is false (`C8Y_SETTINGS_DEFAULTS_DRY` can turn an apply into a dry run) and that `host` is the tenant the user confirmed.
   8. Verify through the apply report: `summary.status` is `success` and no result is `failed`. Report `created`, `updated`, `deleted` and `unchanged` per item. Only the comparing sections can be expected to show `unchanged` in a later dry run; for list-only sections use a read-only check (for example `c8y software versions list`) if the user wants proof.
5. **More**: links to `reference.md` (validate JSON fields, report fields including `formatVersion` and `delete`, exit codes and the rule for `2` through c8y, the dry run table) and `patterns.md`.
6. **Common errors and fixes**: unknown field (check `hint`), exactly-one-of rules (read `Rules:` in the text summary), source not found (`--check-sources`), GitHub rate limit (`GITHUB_TOKEN` or `GH_TOKEN`), missing session, failed items (`--retry-failed 2` after approval).

`patterns.md`: short patterns with tiny YAML snippets (each verified by the consistency test against the schema): GitHub release `latest` with `assets` patterns, `versionSelector`, firmware from a URL, firmware from GitHub (link-only by default; a private repository needs `linkOnly: false` and `tokenFrom`), named `sources` with `ref`, Cloudsmith, a minimal `targets` and `include` example, scheduling the drift check in CI (absolute link to `docs/github-actions.md`).

`reference.md`: the field tables from this proposal, the exit code table with the rule for `2`, and the dry run table (comparing sections vs list-only sections).

### docs/ai-agents.md

A short human guide: what the skill does, how to install it (plugin or `skill --output-dir`, not both; plugin updates follow the default branch), the machine-readable outputs and their `formatVersion`, the exit codes and the rule for `2` through c8y, what a dry run compares, the known limits of `validate -o json`, and an example agent session. The README gets a short "Using tenant-sync with AI agents" section which links here.

## File-by-file change list

No file is touched by two packages.

### Package A: JSON output and exit codes

| File | Change |
|------|--------|
| `main.go` | Exit code constants (`exitOK = 0`, `exitError = 1`, `exitChanges = 2`) and `exitCode(err error) int`: `errExamplesShown` → 0, `errChangesDetected` → 2, anything else → 1. `main()` prints `Error:` unless `errExitFailures` (unchanged) and exits with `exitCode(err)`. Adds `registerCommand(func() *cobra.Command)` and a package-level slice which `newRootCmd` adds after the built-in commands (used by package C's `init()`) |
| `cmd_validate.go` | `-o/--output text|json` with completion; refactor `runValidate` into `collectValidation(...) validateResult` plus `printValidateText` (output unchanged) and `printValidateJSON` (with `formatVersion`). JSON mode returns `errExitFailures` when invalid. New examples: `validate tenant.yaml -o json`, `validate tenant.yaml --check-sources -o json` |
| `validation_errors.go` (new) | `ManifestError`, `manifestFileError`, `ValidationProblem`, `structureErrors`, text fallback, line-to-path lookup with anchored subtree search, warning parsing, `fieldsOfType`, `editDistance` |
| `manifest.go` | The three `invalid manifest` errors return `&ManifestError{Problems: errs}` (same text); local type `plain` in `ApplicationExtensionSpec.UnmarshalYAML` renamed `applicationExtensionFields` |
| `http_source.go` | The `invalid manifest` error in `validateSourceRefs` returns `&ManifestError{...}` (same text) |
| `managed_list.go` | Local type `plain` renamed `managedListFields` (three sites) |
| `include.go` | `label()` returns `&manifestFileError{...}` with the parsed text, also for the unlabelled root (same text); the included-file read error is wrapped in `manifestFileError` |
| `report.go` | `ReportStdout = "-"` constant; `parseReportOutputs` accepts `-` (JSON unless `--report-format markdown`; at most one); `reportOutput.Stdout bool` and a `reportStdout io.Writer` captured at run start; `RunReport.FormatVersion`; `ReportResult.Delete bool` (`json:"delete,omitempty"`); `isDeleteResult(action, detail)`; `writeEarlyFailureReport(w, manifest, dryRun, err)` for `-` |
| `sync.go` | `Syncer.record` sets `Delete` with `isDeleteResult` |
| `cmd_run.go` | See below |
| `cmd_validate_test.go` (new) | Tests below |
| `validation_errors_test.go` (new) | Tests below |
| `report_test.go` | `--report -` tests; `TestRunFailOnChange` additionally asserts `exitCode(err) == 2`; `TestIsDeleteResult` |
| `main_test.go` | `exitCode` table test; registered command appears in the root |

`cmd_run.go` details:

- When a `-` report is requested, capture the real `*os.File` stdout first and write the report to it directly. Point `os.Stdout` at stderr before the live view and `RedactStdioWith` are set up. Register the "restore real stdout" defer before `defer restoreStdio()`, so it runs last: `RedactStdioWith` restores `os.Stdout` to what it was when called (stderr), and `saveSecrets` prints after the report defer.
- Any error after flag parsing with a `-` report writes the minimal early-failure report to the captured stdout (once; not again when the normal report was written).
- The report defer lets a report write error replace `errChangesDetected` (today it only sets `err` when `err == nil`), so a failed `--report` write exits `1`.
- The redaction defer keeps the sentinel classification: the masked error wraps the original sentinel (`Unwrap` to `errChangesDetected` or `errExitFailures`), so masking cannot turn `2` into `1`.
- Flag help of `--report` and `--fail-on-change` mention `-` and exit code 2; `Long` lists the exit codes; new examples `run tenant.yaml --dry --report -` and `run tenant.yaml --dry --fail-on-change --report -`.

### Package B: schema sections

| File | Change |
|------|--------|
| `cmd_schema.go` | Split `GenerateSchema` into `reflectSchema` and marshalling (output byte-identical); flags `--list-sections`, `--section`, `-o/--output json|text` with completions (`--section` completes the top-level names); new examples `schema --list-sections`, `schema --section software -o text`, `schema --section software.source`, `schema --section targets`; `Long` text mentions the modes |
| `schema_sections.go` (new) | Path resolution (including managed lists), `$defs` pruning, list, text summary renderer, example extraction from `manifestTemplate` (whole section, capped, with the commented-block fallback) |
| `schema_sections_test.go` (new) | Tests below |
| `cmd_export_test.go` | `TestOutputFileFlagHasNoShorthand`: drop `schema` from the loop and add an assertion that `schema -o out.yaml` fails with the invalid-format error |

`tenant.schema.json` does not change. `cmd_init.go` and `tenant.example.yaml` are read, not edited.

### Package C: skill, plugin packaging and docs

| File | Change |
|------|--------|
| `.claude-plugin/marketplace.json` (new) | As above |
| `plugins/c8y-tenant-sync/.claude-plugin/plugin.json` (new) | As above |
| `plugins/c8y-tenant-sync/skills/c8y-tenant-sync/SKILL.md` (new) | As outlined |
| `plugins/c8y-tenant-sync/skills/c8y-tenant-sync/reference.md` (new) | As outlined |
| `plugins/c8y-tenant-sync/skills/c8y-tenant-sync/patterns.md` (new) | As outlined |
| `cmd_skill.go` (new) | `//go:embed plugins/c8y-tenant-sync/skills/c8y-tenant-sync`; `newSkillCmd()` with `--output-dir` and `--force` (writes every embedded file, prints the directory), examples; `func init() { registerCommand(newSkillCmd) }` |
| `cmd_skill_test.go` (new) | Tests below |
| `docs/ai-agents.md` (new) | Human guide |
| `README.md` | Commands table: `skill` row, `schema` row mentions `--list-sections` and `--section`, `validate` row mentions `-o json`; Run flags table: `--report` accepts `-`, `--fail-on-change` exits 2; Run reports: `--report -` paragraph, `formatVersion` and `delete`; replace the "one exit code for every failure" paragraph in "Moving from the microservice-deployer" with the exit code table, the rule for `2` through c8y, a note on the deployer's code `2` row, and a "Changed in" note for `--fail-on-change`; the dry run wording ("2: the run would write or check at least one item"); IDE completion section: a paragraph on schema sections; new section "Using tenant-sync with AI agents" (after "CI/CD Integration") linking `docs/ai-agents.md`; Features list: one bullet |
| `docs/proposals/agent-friendly-cli.md` | Status set to `implemented` at the end |

## Test plan

All tests use the existing helpers: `runRoot` (`cmd_init_test.go`), `captureStdio` (`redact_test.go`), `runForReport`, `setupRunAgainst` and `readReport` (`report_test.go`), `newFakeC8y` (`fakec8y_test.go`).

### Package A

- `TestValidateJSONValid`: a valid manifest with an include; stdout is a single valid JSON document, `formatVersion` 1, `valid` true, `sections` counts (only set keys), `includes`, empty `errors`; no error returned.
- `TestValidateJSONUnknownField`: `software: [{sourcee: ...}]`; one error with code `unknown_field`, `line`, `path` `software[0].sourcee`, `section` `software`, `hint` containing `"source"`, `schema` command; the command returns `errExitFailures` and stderr has no `Error:` line.
- `TestValidateJSONNestedUnknownField`: an unknown key under `alarmMapping` at a known file line gives `unknown_field`, `line` of the enclosing node and the correct `path` (not the inner line); same for `applications[0].extensions: {mode: exact, itemz: [...]}`, whose hint lists `mode, items`.
- `TestValidateJSONPlainDecodeError`: a bad `include` entry (`- file: x`) and an invalid alarm severity give `unknown_field` and `type` with a line, not `load`.
- `TestValidateJSONRuleErrors`: two rule violations (`retentionRules[0]` maximumAge 0, `tenantOptions[0]` missing key) give two entries with code `invalid` and the paths split off.
- `TestValidateJSONSourceRefs`: an unknown `ref` gives code `invalid` from `validateSourceRefs`.
- `TestValidateJSONSyntaxError`: broken YAML gives code `syntax` with the line and an empty `path`.
- `TestValidateJSONIncludedFile`: an error in an included file has `file` set to the included file and the path from that file's text; a missing include is `load` with `file` set to the including file.
- `TestValidateJSONMergedProblems`: with an include, a merged-manifest rule error has an empty `file`; with a single root and no include it has the root.
- `TestValidateJSONWarnings`: warnings have code `warning`, `path` and `section`.
- `TestValidateJSONMissingFile`: code `load`, `valid` false, JSON still printed.
- `TestValidateJSONStdin`: `validate - -o json` works and `path` is set for line based errors (the lookup runs on the parsed text).
- `TestValidateJSONNoSecretLeak`: a `${SECRET}` expanded into an invalid field does not appear in stdout.
- `TestValidateJSONCheckSources`: a local missing path gives a `sources` entry with `ok` false and an `errors` entry with code `source`.
- `TestValidateTextUnchanged`: the text output of a fixed manifest matches the current output (guards the refactor).
- `TestValidateBadOutput`: `-o yaml` is an error, plain stderr, no JSON.
- `TestStructureErrors` (table): path regex cases (`tenantOptions[0]: ...`, `applications[1].renamedFrom[0]: ...`, `certificateAuthority.enabled is required`, `microservices "x": ...`, `wait.timeout must be ...`, no path); nested `line N: ... line M:` uses `N`; `ManifestError.Error()` text equals the old format. The regex compiles (no lookahead).
- `TestPathAtLine` (table): mapping keys, nested sequences, flow style with the key named in the message, out-of-range lines, anchored subtree search.
- `TestUnknownFieldHint`: typo suggestions, the renamed local types, and the no-suggestion case.
- `TestRunReportStdout`: `run --dry --report -` against the fake tenant; stdout parses as a `RunReport` with `formatVersion` 1 and no other bytes, the banner and summary are on stderr; with `--report-format markdown` stdout is Markdown; `--report - --report run.json` writes both and they are equal; two `-` is an error.
- `TestRunReportStdoutEarlyFailure`: an invalid manifest and a missing session with `--report -` write the minimal report (`summary.status` failed, `error` set, empty `results`) and exit `1`; a file report in the same case writes nothing (unchanged behavior).
- `TestRunReportStdoutRestoresStdout`: after `runRoot` returns, `os.Stdout` is the original file; a non-dry run which generates secrets leaves stdout holding only the report.
- `TestRunReportStdoutRedacts`: a secret from `valueFrom: {env: ...}` is masked in the stdout report and in the early-failure `error`.
- `TestRunReportWriteFailsWithChanges`: `--fail-on-change` with changes and an unwritable `--report` path exits `1`, not `2`.
- `TestIsDeleteResult` (table): every planned-delete detail used in the code today, `deleted`, and non-delete details such as `create` and `update version`.
- `TestRunReportDelete`: a dry run with `state: absent` and `mode: exact` entries against the fake tenant marks those results `delete: true` and others not.
- `TestExitCode` (table): nil 0, `errExamplesShown` 0, wrapped `errChangesDetected` 2, redacted wrapped `errChangesDetected` 2, `errExitFailures` 1, other 1; a sweep over the package's other sentinel errors asserts none maps to 2.
- `TestRunFailOnChange` (existing) also asserts `exitCode(runErr) == 2`; a new case with a failed item and a change asserts exit 1.
- Existing tests which assert `invalid manifest` texts keep passing unchanged.

### Package B

- `TestSchemaFileUpToDate` (existing) passes: the refactor keeps the output byte-identical.
- `TestOutputFileFlagHasNoShorthand` (existing, edited): `schema` dropped from the loop; `schema -o out.yaml` fails with the invalid-format error.
- `TestSchemaListSections`: every root property appears once, in schema order; `-o json` parses; `runSection` is true exactly for `SectionOrder`; managed lists have type `list`.
- `TestSchemaSectionCompiles`: for every root property, `--section <name>` output compiles with `santhosh-tekuri/jsonschema` with metaschema validation on (all refs resolve, no `$id` fragment) and holds no unreferenced `$defs` (for `software`, no `UserSpec`).
- `TestSchemaSectionValidatesExample`: for every section with an active example in `tenant.example.yaml`, the example value validates against the section schema.
- `TestSchemaSectionPath`: `software.source`, `targets.credentials`, `applications.extensions`, `alarmMapping.type` and `users.globalRoles` resolve; `software.nope` and `nope` fail with the valid names listed.
- `TestSchemaSectionText`: for every root property, `-o text` succeeds, is under 16 KB, names every property of the section's item type, and contains `Example` when `hasExample`; the example is capped at 80 lines with a `more lines` note; `firmware` shows the `url` variant; `targets` and `include` take the commented block; managed lists render the `{mode, items}` alternative.
- `TestSchemaRulesText` (table): the real `SoftwareSpec`, `Source` and `FirmwareSpec` render their `Rules:` line including the `without` exclusions.
- `TestSchemaFlagConflicts`: `--list-sections --section x` is an error; `-o text` without a mode is an error.
- `TestSchemaSectionOutputFile`: `--section software --output-file f.json` writes the same bytes as stdout.

### Package C

- `TestSkillPrints`: `skill` prints the embedded `SKILL.md`, equal to the file on disk.
- `TestSkillOutputDir`: writes every file of the skill directory to `DIR/c8y-tenant-sync/` and prints the directory; a second call fails without `--force` and succeeds with it.
- `TestSkillFrontMatter`: `name` equals the directory name, `description` is set and under 1024 characters.
- `TestSkillLinks`: every relative link in the skill files stays inside the skill directory; links to the rest of the repository are absolute GitHub URLs.
- `TestPluginManifests`: `marketplace.json` and `plugin.json` parse; the plugin name matches; the marketplace `source` directory contains `.claude-plugin/plugin.json` and the skill.
- `TestSkillCommandsExist`: in every skill file and `docs/ai-agents.md` (code spans and code blocks), take only lines which start with `c8y tenant-sync` (after an optional `c8y --session <name>`), cut at the first shell operator (`>`, `2>`, `|`, `;`, `&&`, `$?`, `<`), split into words, resolve the command with `root.Find`, and check that every `--flag` and short flag (`-o`) exists on that command. This keeps the skill in sync with A and B.
- `TestSkillYAMLSnippetsValidate`: every fenced `yaml` block in the skill files which starts with a top-level manifest key validates against the generated schema (`compileSchema`, `validateYAML` from `cmd_schema_test.go`).
- `TestSkillProse`: skill files and `docs/ai-agents.md`, front matter skipped (the `description` is checked only for length): no em-dash; outside code spans and code blocks, no uppercase `C8Y` and no standalone word `c8y` used as a product name. The tokens `go-c8y-cli`, `c8y tenant-sync` and `c8y MCP server` are allowed.
- `TestAllCommandsHaveExamples` (existing) covers `skill`; `TestExamplesFlag` gets a `skill --examples` case.

Order: B any time; A before C; C's tests run after A and B are in the tree.

## Manual verification

Offline, against the built binary, from the repository root:

```sh
set -u
go build -o bin/c8y-tenant-sync . && B=./bin/c8y-tenant-sync
W=$(mktemp -d)

# 1. Full schema unchanged
$B schema | cmp - tenant.schema.json && echo "schema unchanged"

# 2. Schema sections
$B schema --list-sections
$B schema --list-sections -o json | jq -e 'map(.name) | index("software") != null'
$B schema --section software | jq -e '(has("$id") | not) and (."$defs" | has("Source") and (has("UserSpec") | not))'
$B schema --section software -o text | head -40
$B schema --section firmware -o text | grep -q "url:" && echo "firmware url variant shown"
$B schema --section alarmMapping.type -o text | head -10
$B schema --section targets -o text | grep -q Example && echo "targets example from comment block"
$B schema --section nope; echo "exit $? (expect 1)"
$B schema -o text; echo "exit $? (expect 1)"

# 3. validate -o json
$B init "$W/tenant.yaml"
$B validate "$W/tenant.yaml" -o json | jq -e '.formatVersion == 1 and .valid == true'
printf 'software:\n  - sourcee:\n      path: ./x\n' > "$W/bad.yaml"
$B validate "$W/bad.yaml" -o json > "$W/out.json"; echo "exit $? (expect 1)"
jq -e '.valid == false and .errors[0].code == "unknown_field" and .errors[0].path == "software[0].sourcee"' "$W/out.json"
printf 'alarmMapping:\n  - type: a\n    severity: MAJOR\n  - type: b\n    severity: MINOR\n    bogus: 1\n' > "$W/nested.yaml"
$B validate "$W/nested.yaml" -o json | jq -e '.errors[0].path == "alarmMapping[1].bogus"'
cat "$W/bad.yaml" | $B validate - -o json | jq -e '.errors[0].path == "software[0].sourcee"'
printf 'retentionRules:\n  - dataType: ALARM\n    maximumAge: 0\n' > "$W/rule.yaml"
$B validate "$W/rule.yaml" -o json | jq '.errors'
$B validate "$W/missing.yaml" -o json | jq -e '.errors[0].code == "load"'
$B validate "$W/bad.yaml" 2>&1 | head -5    # text mode unchanged

# 4. run --report - (dry run without a session: no tenant needed)
env -u C8Y_HOST -u C8Y_SESSION $B run "$W/tenant.yaml" --dry --report - --noProgress 2>"$W/err.txt" > "$W/report.json"
echo "exit $?"; jq -e '.formatVersion == 1 and .dryRun == true' "$W/report.json" && grep -q "Tenant Sync" "$W/err.txt" && echo "human output on stderr"
printf 'tenantOptions:\n  - category: c\n    key: k\n    value: v\n' > "$W/opt.yaml"
env -u C8Y_HOST -u C8Y_SESSION $B run "$W/opt.yaml" --dry --fail-on-change --report - --noProgress > /dev/null 2>&1; echo "exit $? (expect 2: would write or check)"
printf 'tenantOptions: []\n' > "$W/empty.yaml"
env -u C8Y_HOST -u C8Y_SESSION $B run "$W/empty.yaml" --dry --fail-on-change --report - --noProgress > /dev/null 2>&1; echo "exit $? (expect 0)"
$B run "$W/bad.yaml" --dry --report - > "$W/early.json" 2>/dev/null; echo "exit $? (expect 1)"
jq -e '.summary.status == "failed" and (.error | length > 0) and .results == []' "$W/early.json" && echo "early failure report"

# 5. Skill
$B skill | head -5
$B skill --output-dir "$W/skills" && ls "$W/skills/c8y-tenant-sync"   # SKILL.md patterns.md reference.md
$B skill --output-dir "$W/skills"; echo "exit $? (expect 1 without --force)"
jq . .claude-plugin/marketplace.json plugins/c8y-tenant-sync/.claude-plugin/plugin.json > /dev/null && echo "plugin json ok"

# 6. Through c8y (needs go-c8y-cli v2.58 or later with the extension installed from this folder)
c8y extensions install . 2>/dev/null || true
c8y tenant-sync validate "$W/bad.yaml" -o json > /dev/null; echo "exit through c8y $? (expect 1)"
env -u C8Y_HOST -u C8Y_SESSION c8y tenant-sync run "$W/opt.yaml" --dry --fail-on-change --report - --noProgress > "$W/c8y.json" 2>/dev/null; echo "exit through c8y $? (expect 2)"
jq -e '.summary.status == "success" and .summary.changes > 0' "$W/c8y.json" && echo "2 confirmed by the report"

# 7. Full test suite
go test ./... && go vet ./...
```

If step 6 shows `1` instead of `2`, the installed c8y maps extension exit codes: document the minimum c8y version in the README and the skill. The skill's rule (confirm `2` with `summary`) already covers both cases.

## Review decisions

Two independent reviews (compatibility and correctness; agent usability) were applied. All must-fix items are in. Should-fix items are in, except as noted.

Applied, in short:

- Nested decode errors anchor on the outer line and search the subtree; plain decode errors get a text fallback; the path regex has no lookahead; the line lookup runs on the parsed in-memory text (stdin, URL, bundle and sops work; the text is never printed); `TestOutputFileFlagHasNoShorthand` moves to package B; section schemas have no `$id`.
- Dry run semantics corrected everywhere: `2` means "would write or check"; verification uses the apply report; the skill has the comparing vs list-only table; the dry run shows the target selection, not the tenants.
- `delete` marker on report results (set centrally in `Syncer.record`), `formatVersion` on both JSON outputs, warnings in the error shape, `sections` lists only set keys.
- Early-failure report for `--report -`; report write errors win over `2`; redaction keeps the sentinel; stdout restore order fixed and tested.
- Exit code `2` is confirmed through the report (c8y `ExitCancel`, panics); c8y's 100+ codes documented.
- Examples: whole section capped at 80 lines, dotted paths from every item, commented `# key:` blocks; managed lists and the real one-of shapes rendered; sample outputs no longer invent fields.
- Skill: progressive disclosure (`reference.md`, `patterns.md`), whole directory embedded, absolute links outside the plugin, session handling, secrets workflow, scoped `--only`, never apply `init --full`, approval for `hooks`, `commands` and `--allow-remote-commands`, `--force` after approval, file report for the apply, `jq` queries instead of reading the whole report, `dryRun` and `host` checks, discovery through `--help` and `--examples`, README of the installed extension.
- Smaller items: fourth `invalid manifest` site in `http_source.go`, included-file read error labelled, local `plain` types renamed, merged-manifest problems have no `file`, `-o text` without a mode is an error, flag errors stay plain, `-o` after `tenant-sync`, prose test relaxed, command test parses only `c8y tenant-sync` lines and stops at shell operators, "do not contact Cumulocity" wording, `skill --output-dir` prints the path, pick plugin or local copy, trigger words in the description, no-version update behavior documented.

Not applied, with reasons:

- **`newSkillCmd()` directly in `newRootCmd` instead of `registerCommand` (review 1 nit 22, review 2 nit 25).** `main.go` belongs to package A, and the packages must stay file-disjoint. Adding the call in A would make A depend on a symbol from C; adding it in C would put `main.go` in two packages. `registerCommand` is a few lines and keeps registration ordered in `newRootCmd`. It can be folded into the `AddCommand` list in a follow-up once all three packages are merged.
- **`run --dry --resolve-targets` (review 2 must-fix 1, optional part).** It needs API calls in the dry-run target path and its own tests; the required part (the skill states the selection and lists tenants read-only) is applied. Left as a follow-up, as listed under out of scope.
- **Recover panics in `main` so they do not exit `2` (implied by review 2 should-fix 6).** Panics in worker goroutines cannot be recovered from `main`. The applied fix is the documented rule that `2` counts as "changes" only when the stdout report confirms it.
