# Proposal: features to replace the microservice-deployer

Status: mostly implemented (2026-12-02). Every `now` item is merged or in review. Still open: 5 (pinning tags) and the listing question of 3.

## Summary

The [microservice-deployer](https://github.com/Cumulocity-IoT/microservice-deployer) (MSD) is a Docker image which downloads microservices, web applications and UI plugins and uploads them to a tenant. Teams run it from CI or as a Kubernetes job rendered from a Helm chart, configured with flags or environment variables.

c8y-tenant-sync already covers most of it: microservices, web applications and extensions from sources, version-based skipping, subscriptions, application keys, `--force`, local files, GitHub releases and dry runs. On top of that it syncs many sources and tenants in one run, and has reports, drift checks, sops secrets and composable manifests.

This proposal lists what tenant-sync is missing to replace MSD, so each item can be decided on its own. It is based on MSD v7 (commit `2e2c0cb`, 2026-12-01).

## Decisions

Each item is decided as `now`, `future` or `not now`. The notes link to the sections which answer the questions raised. Status links to the pull request which implemented it.

| # | Feature | Effort | Decision | Status | Notes |
|---|---------|--------|----------|--------|-------|
| 1 | Manifest overrides | Large | now | done ([#34](https://github.com/reubenmiller/c8y-tenant-sync/pull/34)) |  |
| 2 | Several variants of one microservice | Small (after 1) | now | done ([#37](https://github.com/reubenmiller/c8y-tenant-sync/pull/37)) |  |
| 3 | HTTP sources with credentials | Medium | now | done ([#33](https://github.com/reubenmiller/c8y-tenant-sync/pull/33)) |  |
| 4 | Rolling tags and tag realignment | Medium | now | done ([#38](https://github.com/reubenmiller/c8y-tenant-sync/pull/38)) |  |
| 5 | Pinning extension tags to a version | Small (after 4) | open | open | Needs more context with examples: see [when this happens](#when-this-happens) |
| 6 | Extension availability | Small | now | done ([#35](https://github.com/reubenmiller/c8y-tenant-sync/pull/35)) |  |
| 7 | Waiting until a microservice is ready | Medium | now | done ([#45](https://github.com/reubenmiller/c8y-tenant-sync/pull/45)) | Blocking or concurrent waiting, and an optional rollback: see [7](#7-waiting-until-a-microservice-is-ready) |
| 8 | Configurable retries and timeouts | Medium | now | done: request retries ([#43](https://github.com/reubenmiller/c8y-tenant-sync/pull/43)); `--retry-failed` in review ([#49](https://github.com/reubenmiller/c8y-tenant-sync/pull/49)) | Request retries plus a retry of the failed items of a run: see [8](#8-configurable-retries-and-timeouts) |
| 9 | Renaming applications and changing keys | Medium | now | done ([#47](https://github.com/reubenmiller/c8y-tenant-sync/pull/47)) |  |
| 10 | Container image and Helm chart | Medium | image + example Helm chart now; Kubernetes operator not now | in review ([#50](https://github.com/reubenmiller/c8y-tenant-sync/pull/50)) | A Job plus an optional CronJob: see [10](#10-container-image-and-helm-chart) |
| 11 | keepBinaries for microservices | Small | now | done ([#41](https://github.com/reubenmiller/c8y-tenant-sync/pull/41)) | Also keeps the binary a rollback (7) goes back to |
| 12 | Exit codes per failure category | Small | now | done ([#46](https://github.com/reubenmiller/c8y-tenant-sync/pull/46)) | Documentation only |
| 13 | Importing a deployer configuration | Small | now | done ([#48](https://github.com/reubenmiller/c8y-tenant-sync/pull/48)) |  |

Not proposed: the deprecated MSD flags `--deliverUiPluginsOldMode`, `--deliverApplicationsOldMode`, `--applications-name-appkey-map` and `--microservices-name-appkey-map`, and `--noTenantInUsernameCheck`.

## Already covered

| MSD | tenant-sync |
|-----|-------------|
| `--microservices` | `microservices[].source` (uploaded when the source version differs from `manifest.version`) |
| `--applications` | `applications[].source`, with `keepBinaries` and `owner: current\|target` |
| `--ui-plugins` | `extensions[].source` |
| `--install-ui-plugins` | `applications[].extensions` (additive or exact) |
| `--tag-ui-plugins` | `extensions[].tags` (for newly uploaded versions only, see 4) |
| `--skipSubscription` | Leave the subscription out, or `subscribed: false` |
| Key mappings | `key` and `contextPath` (used when the application is created) |
| `--forceUpload` | `--force` |
| `releases/latest` GitHub URLs | GitHub sources (`release`, `tags`, `{component}`, prereleases) |
| `/localfs` bind mounts | `source.path` |
| `--dry` | `--dry`, `--report`, `--fail-on-change` |
| One source and one tenant per run | Any number of sources, and `targets` |

## Features

### 1. Manifest overrides

A build ships one `cumulocity.json`, so every environment gets the same size, scaling and roles. MSD patches the manifest in its downloaded copy of the zip before the upload, so each environment can set its own values without a new build.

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

- Fields as in MSD: `resources`, `requestedResources`, `replicas`, `scale`, `appendRequiredRoles`, `livenessProbe` and `readinessProbe` (timings only; the check stays as shipped), `description`. For web apps only `description`, since the toolkit deploys a nested `c8y.application` object instead of the manifest fields.
- **Drift-based upload.** The version alone no longer decides. The microservice is uploaded again at the same version when the stored manifest lacks a value the entry sets, so a size change needs no new release. Values the entry doesn't set are not compared. `--dry --fail-on-change` reports such drift.
- **Removing an override.** Removing a value leaves the tenant unchanged until the next version, as in MSD, unless we compare with the shipped manifest too. Decided and implemented: the exact comparison. The microservice is uploaded again when the stored manifest differs from the shipped manifest plus the overrides, so removing an override reverts it, and `manifest: {}` reverts all of them.
- Per-environment values come from `include`: a base manifest declares the microservice and each environment's file adds `manifest`. The include merge must combine the two entries field by field, not replace the whole entry.
- Validation as in [MSD ADR-0002](https://github.com/Cumulocity-IoT/microservice-deployer/blob/main/decisions/mdep-adr-0002-manifest-overrides.md): Kubernetes quantities, role names, probe ranges, requests not above limits.

### 2. Several variants of one microservice

MSD can deliver one zip as several microservices, for example `my-engine-small` and `my-engine-large`. In tenant-sync these are two entries with the same source and different `name` and `manifest`. Requires 1, plus a cache so the zip is downloaded once per run. The variants share a context path unless the entries set their own `contextPath`, so validation should reject two subscribed variants with the same context path.

### 3. HTTP sources with credentials

`source.url` is only referenced today. MSD downloads from any server, such as Artifactory, Nexus or a staging server, with basic auth.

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
```

- A named, reusable source avoids repeating credentials.
- Credentials are sent only while redirects keep the same scheme, host and port, as in MSD.
- Resumable downloads and retries, see 8.
- The version comes from the filename, as for local files. A `version` field covers URLs without one.
- Open question: whether a listing (for example `latest` in an Artifactory folder) is needed, or exact paths are enough. The implementation supports exact paths only.

### 4. Rolling tags and tag realignment

`extensions[].tags` applies only to a newly uploaded version. MSD also:

- moves rolling tags (`stable`, `1018-stable`) to the newest version and off the previous one;
- realigns the tags when the version is already on the tenant, so a skipped upload still ends with the expected tags;
- adds `<websdk-major>-stable` from the `webSdkVersion` in `cumulocity.json`.

```yaml
extensions:
  - name: my-widget-plugin
    source: {...}
    tags: [latest, stable]     # moved to the version of the source on every run
    webSdkStableTag: true      # adds e.g. 1018-stable
```

Making `tags` declarative (the version of the source carries these tags, on every run) covers both rolling tags and realignment. `latest` is never removed from a version before another one holds it.

### 5. Pinning extension tags to a version

MSD's `--revert plugin@1.1.0:stable,good` moves tags back to an older version of a UI plugin, without uploading anything.

#### Why tags matter

An extension holds several versions, and tags name some of them. Web applications install an extension either at a fixed version or at a tag. `applications[].extensions` resolves a tag such as `my-widget-plugin@stable` to the version that carries it on each run, so moving a tag changes what every application installed at that tag loads after the next run. The tag is the switch which decides what users get.

#### When this happens

1. **A bad release.** CI uploads `my-widget-plugin` 1.2.0 with `latest` and `stable`. Users then report that a dashboard widget no longer renders. The fix will take days. Until then, `latest` and `stable` should point at 1.1.0 again, which is still on the extension, so every application installed at those tags goes back to 1.1.0.
2. **A shared extension used by many tenants.** The management (or an enterprise parent) tenant uploads an extension once and shares it. Applications in hundreds of tenants install it at `stable`. A rollback is one tag move in one tenant instead of a change to every application.
3. **A release line held back.** A tenant must stay on the 1018 line while 1020 is tested. `1018-stable` stays on the newest 1018 version, even though newer versions are uploaded with `latest`.

#### How it would look

With 4, the tags follow the version of the source. So the rollback in the first case needs no new field: pin the source to the good release, and the next run moves the tags back to 1.1.0. Nothing is downloaded, since 1.1.0 is already on the extension:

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

Removing the pin later, once 1.2.1 is released, moves the tags forward again. A GitOps rollback is then an ordinary commit, which is reviewed and reverted like any other change, unlike MSD's one-off `--revert` flag.

A separate `version` field is needed only when the source can't resolve the old version any more, for example when a release was deleted, or an HTTP source (3) only serves the newest file:

```yaml
extensions:
  - name: my-widget-plugin
    version: 1.1.0               # must already be on the tenant; the source isn't read
    tags: [latest, stable]
```

#### Recommendation

Do 4 with declarative tags and document the pinning pattern above, which covers cases 1 and 2. Decide on the `version` field once 3 shows whether sources without old versions are common. Case 3 needs two entries for the same extension (one per release line, each with its own tags) and is worth a test with 4.

### 6. Extension availability

MSD sets the availability of uploaded plugins (`MARKET`, `SHARED` or `PRIVATE`, default `PRIVATE`). Add `extensions[].availability`, set when the extension is created and kept in sync afterwards.

### 7. Waiting until a microservice is ready

MSD waits after the uploads and checks once more that each application is on the tenant at the expected version. tenant-sync reports an upload as done when the request succeeds, but a microservice can take minutes to pull its image and start, and can fail its probes after that.

A microservice counts as ready when its active binary is the uploaded one and the platform reports its instances as running and ready (the status the Administration application shows on the microservice's Status tab).

#### Blocking or concurrent

Waiting for each microservice in turn would make a run with several microservices very slow, so waiting is a mode:

| `wait.mode` | Behavior | Use it when |
|-------------|----------|-------------|
| `none` (default) | As today: the entry is done when the upload succeeds | Readiness doesn't matter to the run |
| `deferred` | The run carries on with the other entries and sections. Every deferred microservice is checked together, concurrently, after the last section, and an entry that isn't ready by its timeout fails then | Most deployments: the waits overlap with the rest of the run and with each other, so the run takes about as long as the slowest start-up |
| `blocking` | The section waits for this microservice before the next entry | Something later in the run needs it: a web application or extension which calls it, a `commands` step, or another microservice which depends on it |

```yaml
microservices:
  - name: my-service
    source: {...}
    wait:
      mode: deferred
      timeout: 5m              # fail the entry when it isn't ready by then
      onFailure: rollback      # or: fail (default)
```

A `--wait none|deferred|blocking` flag sets the default for every microservice uploaded in the run, so the manifest can stay the same between a quick dev run and a careful production run. With `--dry` nothing is uploaded, so nothing is waited for.

#### Rollback

`onFailure: rollback` makes the previously active binary active again when the new one doesn't become ready in time. The entry is still reported as failed, with the version it went back to:

```
  ✗ [microservices] my-service (failed): version 1.4.0 not ready after 5m (0/2 instances ready); rolled back to 1.3.2
```

- Rollback reactivates a binary which is still on the microservice. It needs the previous binary to be kept, so `keepBinaries` (11) must be 2 or more, or unset. Validation warns about `onFailure: rollback` with `keepBinaries: 1`.
- A microservice which was new in this run has nothing to go back to. Rollback leaves it in place, failed.
- Overrides (1) are part of the uploaded binary's manifest, so rolling back also restores the previous size and roles.
- The rolled-back microservice is not waited for again. Its earlier state was already known to be running, and a second wait would make a failed run even slower.
- Web applications have `activeVersionId` too, but no readiness to check, so `wait` applies to microservices only.

### 8. Configurable retries and timeouts

MSD retries downloads and platform requests with backoff, including 5xx responses, HTML pages from proxies and stalled transfers, and resumes large downloads. tenant-sync only retries credential lookups.

Two levels of retry complement each other.

#### Request retries

- Flags `--retries` and `--timeout`, also in the manifest or the extension settings.
- Retry downloads (resume with `Range`) and idempotent platform requests on 408, 429, 5xx and connection errors, honoring `Retry-After`.
- These handle short failures (a dropped connection, a proxy restart) without repeating anything else.

#### Retrying the run

Most of a run is idempotent: every section compares the tenant with the manifest and only changes what differs. So applying the manifest again after a failure is safe, and fixes failures which outlast a few request retries, such as a tenant which is slow to settle after a microservice upload, or an item which depends on another one which failed the first time.

Repeating the entire run isn't ideal, though:

- Every section lists the tenant again, and every source is resolved again (GitHub API calls count against the rate limit).
- `commands` and hooks are shell commands which aren't necessarily idempotent, and would run twice.
- Waiting for microservices (7) would start over.

So the proposal is `--retry-failed N` (default 0): after the run, apply again only the sections with failed items, up to N times, with a backoff in between. Items which succeeded aren't touched, since the section compares again and finds them unchanged. Commands and hooks of a section are repeated only when that section failed, and a failed hook is never retried. The report records each attempt, and an item which failed and then succeeded is reported once, as its final action, with the number of attempts.

Retrying per section rather than per item keeps the order between sections (a role created before the user who gets it), and keeps the retry simple, since the sections already work out what to change.

As implemented ([#49](https://github.com/reubenmiller/c8y-tenant-sync/pull/49)), with these details:

- Retries run only for the target tenants with failures. A section stopped by an error runs again with every section after it, and targets the run never reached run in full.
- Commands rerun only the failed group, from the failed action on, so actions which succeeded never run twice.
- A failing `pre` hook or a cancelled run ends without retries. Microservices which didn't become ready (7) are not retried, since a retry would deploy the version which just failed to start again.
- `--retry-failed-delay` (default 30s) doubles with each retry, up to 5 minutes. Both settings are flags only, not part of the manifest.

### 9. Renaming applications and changing keys

`key` and `contextPath` are used only when the application is created. MSD can rename a web app in place, or move it to a new context path together with a new name. The question is mostly whether tenant-sync should identify an application by something other than its name (for example `renamedFrom: old-name`), so that a rename doesn't create a second application.

### 10. Container image and Helm chart

Teams run MSD as a Kubernetes job from a HelmRelease. To replace it there:

- Publish an image with `c8y` and the extension from `release.yml` (multi-arch, non-root, pinned versions).
- An example Helm chart which renders the manifest from values (or mounts it from a ConfigMap), takes the tenant credentials from a Secret, and runs `c8y tenant-sync run` as a Job, with the report in the logs.
- Document running the image in GitHub Actions and GitLab CI.

Decided: the image and an example Helm chart now, a Kubernetes operator not now. tenant-sync already reconciles on each run: it compares the tenant with the manifest and only changes what differs. A Job applies the manifest on each release upgrade, and a CronJob gives periodic reconciliation and drift checks (`--dry --fail-on-change`) without a controller, CRDs, RBAC and credential handling to maintain. An operator would mostly add status in the cluster.

As implemented ([#50](https://github.com/reubenmiller/c8y-tenant-sync/pull/50)), with these details:

- The image's entrypoint is the standalone binary, which reads the session from the `C8Y_*` variables. It needs no go-c8y-cli session or config files, and gets the arguments and exit code directly. go-c8y-cli is installed with the extension registered in its system-wide extension folder, so hooks and commands can call `c8y`, and `c8y tenant-sync` works too.
- The chart's Job is a `post-install,post-upgrade` Helm hook with `before-hook-creation`, which avoids the immutable Job spec on upgrades and makes `helm upgrade` wait for the run. Without the hook, the Job is named after a checksum of its pod spec.
- See [Container image and Kubernetes](../kubernetes.md).

### 11. `keepBinaries` for microservices

Web applications delete old binaries with `keepBinaries`; microservices keep every binary. Add the same field to `microservices`.

### 12. Exit codes per failure category

MSD exits with a code per failure category (2 download, 3 platform, 4 subscription, 5 tenant lookup, 6 invalid input, 7 plugin install, 9 conflicting configuration) and prints what it didn't deliver. tenant-sync exits 1 and puts the details in the report.

Decided: documentation only, no new exit codes. Add a section to the README for pipelines moving from MSD which shows how to read the JSON report instead, for example:

```sh
c8y tenant-sync run tenant.yaml --report report.json || true
jq -r '.results[] | select(.action == "failed") | "\(.section)\t\(.item)\t\(.error)"' report.json
jq -e '.summary.status != "failed"' report.json > /dev/null
```

It maps MSD's categories to report sections (download failures appear as failed `microservices`, `applications` or `extensions` items with the source in the error, subscription failures under the same sections, and so on), and lists what replaces MSD's "Undelivered" summary.

### 13. Importing an MSD configuration

`c8y tenant-sync import msd --env-file credentials.env` (or reading the same variables from the environment) writes a manifest from `MICROSERVICE_URLS_STRING`, `APP_URLS_STRING`, `UI_PLUGINS_*`, `MANIFEST_OVERRIDES` and `SKIP_SUBSCRIPTION`. Useful only when many existing Helm charts need to move. Requires 3 for most URLs.

## Suggested order

1. 3, since most MSD sources are not GitHub.
2. 1, then 2.
3. 4 and 6, then a decision on 5.
4. 11, then 7 (its rollback relies on kept binaries).
5. 8 and 9, which are independent.
6. 12 and 13 once the features they describe exist.
7. 10 last.
