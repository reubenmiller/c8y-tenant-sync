# Proposal: faster runs across many target tenants

Status: implemented

## Summary

A run with a `targets` section applies the manifest to one tenant after another. The total time grows linearly with the number of targets, and most of it is spent waiting on the network, not on work the tenants depend on each other for.

This proposal speeds up multi-target runs in three steps, each useful on its own:

1. **Fetch every external resource once per run.** Each source lookup (GitHub, Cloudsmith, HTTP) and each file download happens once, however many targets use it, and every target uses the same result. A rate-limit response stops further requests to that API for the rest of the run.
2. **Separate per-target state from shared state** inside the `Syncer`, with no change in behavior. This is the groundwork for step 3.
3. **Apply targets concurrently** with an opt-in `--target-concurrency N` (and `targets.concurrency` in the manifest), default `1`.

Step 1 is a hard requirement for step 3. Without it, N concurrent targets send N copies of every lookup at the same moment, and a fleet hits the GitHub rate limit faster than it does today.

## Where the time goes today

`Syncer.Apply` (`sync.go`) resolves the targets, provisions their credentials, then loops:

```go
for i := range targets {
    s.activeTarget = &targets[i]
    ...
    s.applyTarget(targetCtx, ctx, manifest, ...)
}
```

`applyTarget` runs every section in `SectionOrder` for that tenant. Within one target, only software version uploads run in parallel (`--concurrency`, default 5). Everything else is sequential, and the next tenant starts only when the previous one is done.

What is already shared across targets:

| Resource | Shared today | Where |
|---|---|---|
| Downloaded files (GitHub assets, URLs, Cloudsmith, HTTP) | Yes, by path in the work directory | `downloadCache` in `sources.go` |
| Microservices and web applications owned by the parent | Yes, created and uploaded once | `appSelfLinks`, `appOwners` |
| Extensions | Yes, uploaded once | `extensionsDone`, `appExtensionsDone` |
| Subscriptions and feature toggles | Read once per tenant | `subscriptionCache`, `featureOverrides` |
| Source lookups (GitHub release lists, Cloudsmith package lists, HTTP directory listings, local globs) | **No**, repeated for every target and section | `SourceResolver.Resolve`, `githubGet`, `cloudsmithGet` |
| Software, firmware and configuration binaries | No, uploaded into each tenant | Tenant-scoped by design |

Two costs stand out:

- **Repeated source lookups.** `resolveSource` calls `Resolver.Resolve` for every repository entry in every target. With 20 targets and 10 GitHub-sourced entries, that is 200 GitHub API calls where 10 would do (more for `tags` selectors, which read the release list page by page). Unauthenticated GitHub API access is limited to 60 requests per hour, so a fleet hits the limit part way through a run, for example:

  ```text
  • [firmware] t297258683: firmware[1]: github api request failed: https://api.github.com/repos/thin-edge/tedge-rugix-image/releases?per_page=100: 403 Forbidden: {"message":"API rate limit exceeded for ..."}
  ```

  Firmware links GitHub assets by URL by default, so nothing is downloaded there: the release list is the only request, and it is repeated for every tenant. A `latest` selector can even resolve to different releases for the first and last target if a release is published during the run.
- **Rate limits are not handled.** GitHub answers a spent rate limit with `403` (or `429`) and `x-ratelimit-remaining: 0`. The `403` is not retried, which is right, since the limit resets only after up to an hour, but every following entry and target still sends its own request and fails the same way, which also delays the reset of the secondary rate limit.
- **Serial targets.** Every target pays the full round-trip latency of every section, one after the other, although the targets don't depend on each other once the parent-owned applications exist.

Before changing anything, we should measure: add the elapsed time per target and per section to the JSON report (`report.go`), so the gain of each step can be shown on a real fleet rather than estimated.

## Step 1: fetch every external resource once per run

The rule: **a run never sends the same external request twice**, whether the request comes from another entry, another section or another target, and whether the targets run one after another or at the same time. Concurrent callers of the same request wait for the first one and get its result.

Three layers cover this, all in `SourceResolver` (one resolver is shared by the whole run):

| Layer | Key | Covers | Status |
|---|---|---|---|
| Downloads | path in the work directory (derived from repo, tag and asset, or the URL) | GitHub assets, `url` sources, Cloudsmith and HTTP files | Exists (`downloadCache.once`) |
| API responses | method, URL and a hash of the credentials sent | `githubGet`, `cloudsmithGet` (`http` sources fetch single files, which the download cache covers) | New |
| Resolved sources | canonical JSON of the source | `Resolve` as a whole, including the local glob | New |

The API response cache is the one that prevents the rate-limit error above. It sits below `Resolve`, so two different sources which read the same release list (for example two firmware entries of one repository with different asset patterns) also share one request. The resolved-source cache on top saves the parsing and matching, and guarantees that every target sees the same files.

### Rate limits

When a response says the rate limit is spent (`403` or `429` with `x-ratelimit-remaining: 0`, or a secondary rate limit message), the resolver:

- stops sending requests with the same credentials to that API host until the limit resets, so later lookups fail at once without a request (a request with a token counts against the limit of the token, not the one of unauthenticated requests);
- reports one clear error, with the reset time (from `x-ratelimit-reset` when `x-ratelimit-remaining` is 0, otherwise from `Retry-After`, as a secondary limit sends) and a hint to set `GITHUB_TOKEN` (or `GH_TOKEN`, or `github.token`) if the request was unauthenticated, which raises the limit from 60 to 5,000 requests per hour;
- still uses the responses already cached, so sources looked up before the limit was reached keep working for every target.

A `429` with a `Retry-After` of at most 2 minutes keeps being retried by the existing retry transport; a longer one is not retried.

### Resolve before the first target

Before the first target is applied, the run resolves every source of the sections it will apply (the same list `validate --check-sources` checks). This:

- sends every lookup once, up front, with a bounded number of concurrent requests;
- prints a warning for each source which can't be resolved, such as a rate limit or a missing release, before the first target is applied (the tenants section, which creates the targets, runs before), rather than in the middle of target 12;
- leaves the per-target sections with cache hits only.

A source which fails here is printed once and not recorded as a result. The entries which use it then fail in each target with the cached error, as they would today, so the report still shows which tenants are affected. `source.parent` is read from the tenant and is not part of this phase.

### Cache rules

The resolved-source cache memoizes `SourceResolver.Resolve` by a canonical key of the source (its JSON encoding, after named sources are expanded). The result, including an error, is cached for the rest of the run.

```go
type resolveCache struct {
    mu      sync.Mutex
    entries map[string]*resolveEntry // key: canonical JSON of the Source
}

type resolveEntry struct {
    once  sync.Once
    files []ResolvedFile
    err   error
}
```

Rules:

- `ResolvedFile` slices are copied on return, so a section which changes a file (for example `fetchFiles` setting `Path`) can't affect another target.
- `source.parent` is not cached: it is read from the tenant and already fails in `Resolve`.
- Errors are cached too. A source which failed for the first target fails the same way for the others, without another request. `--retry-failed` starts a new attempt and clears the cached errors (not the successful responses, and not while a rate limit is still in force), so a transient failure can still recover.
- The API response cache keys on the credentials as well as the URL, so a public and a token-authenticated request to the same URL are not mixed up. The credentials themselves are never stored as a key, only a hash.
- Only successful responses and definite failures (`404`, rate limit) are cached; a connection error is not, since the retry transport already handled it.
- Dry runs benefit as well, since they also list releases.

What this gives:

- One request per distinct lookup and one download per distinct file, however many targets there are.
- Every target gets the same release for `latest` and `latest-N` selectors.
- A run of 20 targets uses about as much of the GitHub rate limit as a run of one.
- A spent rate limit shows up once, early, with a fix, instead of as one failure per entry and target.

This step needs no change to the manifest, and is worth doing even if step 3 is never shipped.

## Step 2: separate per-target state from shared state

Concurrent targets need their own copy of the fields which the `Syncer` resets per target. Today they live on the `Syncer` itself:

| Field | Refs | Kind |
|---|---|---|
| `activeTarget` | 29 in 7 files | per target |
| `dryRunPending` | 8 | per target |
| `roleDeletes`, `globalRoleDeletes`, `deviceGroupDeletes` | 4 each | per target |
| `appSelfLinks`, `appOwners`, `appRenames` | | shared, once per run |
| `extensionsDone`, `appExtensionsDone`, `extensionCache` | | shared, once per run |
| `subscriptionCache`, `featureOverrides` | | shared, keyed by tenant |
| `microserviceWaits` | | shared, once per run |
| `Results`, `attempt`, `lastAttempt` | | shared, append only |

Proposed change:

- Move the per-target fields into a `targetRun` struct, and give each target its own `*Syncer` view which shares a pointer to one `sharedState` and owns one `targetRun`. Section code keeps calling `s.activeTarget`, `s.dryRunPending` and so on through the view, so the 29 `activeTarget` references only change where they are declared.
- Put the shared maps behind `sharedState` with a mutex, and turn the "do this once" maps (`appSelfLinks`, `extensionsDone`, `microserviceWaits`) into keyed once-only operations: the first target to need an application creates or uploads it, and any other target which needs it at the same time waits for that result instead of starting a second upload.
- `record` and `attempt.sectionDone` already take `s.mu` or are easy to put behind it.

With `--target-concurrency 1` the code path is the same as today, so this step is a refactor with no behavior change, covered by the existing tests.

## Step 3: apply targets concurrently

### Interface

```bash
c8y tenant-sync run tenant.yaml --all-children --target-concurrency 4
```

```yaml
targets:
  allChildren: true
  concurrency: 4          # default 1 (today's behavior); the flag overrides it
```

- Allowed range `1` to `20`, like `--concurrency`.
- `--concurrency` keeps its meaning (software uploads within one target). The worst case of concurrent uploads is the product of both values, which the help text says.

### Order of the run

The run keeps its current phases, and only the per-target loop fans out:

1. `tenants` section, once, with the base credentials (unchanged).
2. Resolve the targets (unchanged), and resolve every source once (step 1).
3. `applyMicroservicesFirst` for the targets that need it. Uploading the microservice happens once; the per-target subscription calls run concurrently, bounded by `--target-concurrency`.
4. Provision credentials. The subscription loop over the targets in `resolveServiceUserCredentials` runs concurrently with the same bound. Fetching the service users stays a single call.
5. **Apply the targets with a worker pool of `--target-concurrency` workers.** Each worker runs `applyTarget` for one target at a time: the global pre hooks, every section in `SectionOrder`, the deferred deletes and the post hooks. The order of sections within one target is unchanged.
6. Wait for the uploaded microservices, once (unchanged).
7. Release the credentials, once (unchanged).

### Failures

Today a section error stops the whole run (`applyTarget` returns it and `Apply` returns). With concurrent targets:

- A failing target stops only that target, as today.
- No new targets are started after a failure, so a broken manifest is not applied to the whole fleet.
- Targets already running finish their current target. Cancelling them part way through a section would leave more half-applied tenants than letting them finish.
- The errors of all failed targets are joined, and the summary lists each one with its tenant.
- `--retry-failed` works per target and section already (`retry.targetSections`), so it needs no change.

Ctrl+C still cancels the context of every worker, and the credentials are still released.

### Output

Lines of concurrent targets must not interleave in a way that can't be read. Proposed:

- In an interactive terminal and in CI logs, each target's lines are buffered and printed as one block, headed by `🏢 Tenant: ...`, when the target finishes. A one-line progress message is printed when a target starts and ends, so a long run still shows progress.
- With `--verbose` or `--debug`, lines are printed as they happen, each prefixed with the tenant label, since the debugging value of seeing them live is greater than grouping. Log lines on stderr are not grouped; the retry warnings of Cumulocity requests carry a `tenant` attribute. Source lookups are shared by the targets, so their log lines belong to no single target.
- The JSON and Markdown reports are unchanged: results already carry the target label.

### Hooks

Hooks run per target, so with `--target-concurrency` above 1, hooks of different targets can run at the same time. A hook which writes to a fixed file or depends on global state may break. The documentation will say so, and the hooks already get the target's tenant in their environment (`hookEnv`), which lets a hook use per-tenant paths. If this turns out to be a common problem, a `hooks.serial: true` option could make hooks take a run-wide lock; it is not part of this proposal.

### Load on the platform

All targets live on the same Cumulocity instance in most setups. Parallel targets multiply the request rate:

- The default stays `1`, so nobody gets a higher load without asking for it.
- The existing request retries (`requests.retries`) handle `429` responses.
- Recommended values in the README: 2 to 5 for most fleets; measure before going higher.

## Not in scope

- **Sharing binaries across tenants.** Software, firmware and configuration binaries live in each tenant's inventory, so each target still uploads its own copy (from the one shared download). The way to avoid that today is `github.linkOnly` or a `url` source: the version then points to the external URL and nothing is uploaded at all. Making link-only the default for more sources would change what devices download from, so it is a separate decision.
- **A cache across runs** (for example `--cache-dir` keyed by URL and ETag) would help repeated CI runs. It is independent of this proposal and can be added to `downloadCache` later.
- **Parallel sections within one target.** Sections depend on each other (roles before users, groups before smart groups, deferred deletes after users), so running them concurrently is riskier and gains less than running targets concurrently.

## Rollout

| Step | Change | Risk | Ships on its own |
|---|---|---|---|
| 0 | Per-target and per-section timings in the JSON report | None | Yes |
| 1 | Fetch every external resource once per run, stop on rate limits, resolve before the first target | Low | Yes |
| 2 | Per-target state split, no behavior change | Medium (wide refactor, covered by existing tests) | Yes |
| 3 | `--target-concurrency` and `targets.concurrency`, default 1 | Medium (output, hooks, platform load) | Needs steps 1 and 2 |

Tests to add:

- Step 1: two targets with the same GitHub source make one release request (the fake server counts calls); two sources of one repository with different asset patterns share one request; ten concurrent `Resolve` calls of one source make one request; a rate-limit response stops all further requests to that host and names `GITHUB_TOKEN` in the error; a failed lookup is not repeated within an attempt but is repeated on `--retry-failed`.
- Step 3: with `fakec8y`, N targets with concurrency N finish in about the time of one; a microservice used by all targets is uploaded once; a failure in one target stops new targets from starting and is reported with its tenant; `go test -race` passes.

## Open questions

1. Should a failure stop new targets from starting (proposed), or should the run continue to all targets and report every failure at the end, which suits a drift check with `--dry --fail-on-change` better? An option `--keep-going` could select the second.
2. Is grouped output (proposed) acceptable in CI, or do users prefer live, prefixed lines everywhere?
3. Should the default of `--target-concurrency` become larger than 1 once it has been used for a while?
