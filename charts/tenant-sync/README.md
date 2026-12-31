# tenant-sync Helm chart

An example chart which applies a [c8y-tenant-sync](../../README.md) manifest to a Cumulocity tenant from Kubernetes:

- a **Job** on every install and upgrade of the release (a Helm hook), which replaces a microservice-deployer Job;
- an optional **CronJob**, which checks for drift (`--dry --fail-on-change`) or applies the manifest again on a schedule.

Each run compares the tenant with the manifest and only changes what differs, so running it again is safe. The run report is printed to the pod log. See [Kubernetes and CI images](../../docs/kubernetes.md) for the image, CI examples and a Flux HelmRelease.

The chart is not published to a chart repository. Install it from a checkout, or copy it into your own repository.

## Quick start

Create a Secret with the tenant credentials. The chart never takes credentials from values.

```sh
kubectl create secret generic c8y-credentials \
  --from-literal=C8Y_HOST=https://example.cumulocity.com \
  --from-literal=C8Y_USER=ci-tenant-sync \
  --from-literal=C8Y_PASSWORD='...'
```

Write the manifest into the values:

```yaml
# values.yaml
credentials:
  existingSecret: c8y-credentials
manifest:
  content:
    microservices:
      - name: my-service
        source:
          github:
            repo: example/my-service
            release: v1.4.0
            assets: ["*.zip"]
```

```sh
helm upgrade --install tenant-sync ./charts/tenant-sync -f values.yaml --timeout 35m
kubectl logs job/tenant-sync
```

`helm upgrade` waits for the Job and fails when the run fails. Set `--timeout` above `job.activeDeadlineSeconds` (30 minutes by default).

## Manifest

Set one of:

- `manifest.content`: the manifest as YAML (an object) or as a string. The chart renders it into a ConfigMap.
- `manifest.existingConfigMap`: a ConfigMap you manage yourself, e.g. with a Kustomize `configMapGenerator`. All its keys are mounted in `/manifest`, so the manifest can [include](../../README.md#composing-manifests) the other files of the ConfigMap. `manifest.file` names the manifest key (default `tenant.yaml`).

Files which a ConfigMap can't hold well, such as binaries for the `software` section, are better taken from [sources](../../README.md#sources) or a [bundle](../../README.md#bundles) URL.

## Credentials

`credentials.existingSecret` names the Secret. `credentials.keys` maps each variable to a key of the Secret, so an existing Secret with other key names works too:

| Variable | Default key | Required |
|----------|-------------|----------|
| `C8Y_HOST` | `C8Y_HOST` | yes |
| `C8Y_TENANT` | `C8Y_TENANT` | no |
| `C8Y_USER` | `C8Y_USER` | with a password |
| `C8Y_PASSWORD` | `C8Y_PASSWORD` | with a user |
| `C8Y_TOKEN` | *(not set)* | instead of a user and password |

Keys other than the host are optional: a missing key leaves the variable unset. Set a key to `""` to not set the variable at all, e.g. `keys.user: C8Y_USERNAME` for a Secret which uses `C8Y_USERNAME`.

## Encrypted manifests

For a manifest encrypted with [sops](../../docs/sops.md) and age, put the age key in a Secret and name it in `sops.existingSecret`:

```sh
kubectl create secret generic sops-age --from-file=age.key=keys.txt
```

The key is mounted read-only and `SOPS_AGE_KEY_FILE` points to it. For a cloud KMS or Vault, set their variables with `extraEnv` and a `serviceAccountName` for workload identity instead.

## Arguments

`extraArgs` are added to every run, `job.extraArgs` and `cronJob.extraArgs` to one of them, after `run /manifest/<file>`:

```yaml
extraArgs: [--retry-failed, "2", --wait, deferred]
job:
  extraArgs: [--only, "microservices,applications,extensions"]
```

See [Run flags](../../README.md#run-flags) for all flags.

## Job

With `job.hook: true` (default) the Job is a `post-install,post-upgrade` Helm hook with `hook-delete-policy: before-hook-creation`:

- Helm deletes the previous Job before it creates the next one, so an upgrade never fails on the immutable Job spec, and the last Job and its log stay until the next upgrade.
- `helm upgrade` waits for the Job, and the release fails when the run fails.
- The Job runs on every upgrade, also when only other values changed. Since a run only changes what differs, that is harmless.
- Helm doesn't delete hook resources on `helm uninstall`. Delete the last Job with `kubectl delete job <release>-tenant-sync`.

With `job.hook: false` the Job is a normal resource named after a checksum of its pod spec (manifest, arguments, image), so a change creates a new Job. Helm doesn't wait for it, and a manifest in an existing ConfigMap is not part of the checksum.

`job.backoffLimit` (default 1) retries a failed pod once. Prefer `--retry-failed`, which retries only the failed items within the run.

## CronJob

```yaml
cronJob:
  enabled: true
  schedule: "0 3 * * *"
  driftCheck: true      # --dry --fail-on-change: fails when the tenant drifted
```

With `driftCheck: false` each run applies the manifest, which reverts changes made outside of it. Alert on failed Jobs (e.g. `kube_job_status_failed` from kube-state-metrics) to learn about drift or failed runs. Start a run by hand with `kubectl create job --from=cronjob/<release>-tenant-sync <name>`.

## Files the run writes

The container runs as a non-root user with a read-only root filesystem. It writes:

- work files, such as downloaded binaries, to `/tmp` (an emptyDir, `tmp.sizeLimit`);
- the `--report` file and the values of [generated values](../../README.md#generated-values) (`--secrets-file`) to `data.mountPath` (default `/data`).

`data.volume` is an emptyDir by default, so both are lost when the pod ends. Use a PersistentVolumeClaim when the manifest uses `${generate:NAME}`, so later runs reuse the generated values:

```yaml
data:
  volume:
    persistentVolumeClaim:
      claimName: tenant-sync-data
report:
  enabled: true
  file: report.json
```

## Values

| Value | Default | Description |
|-------|---------|-------------|
| `image.repository` | `ghcr.io/reubenmiller/c8y-tenant-sync` | Image |
| `image.tag` | chart `appVersion` | Image tag |
| `image.digest` | | Pins the image by digest; takes precedence over the tag |
| `imagePullSecrets` | `[]` | Pull secrets, e.g. for a mirror |
| `manifest.content` | `{}` | The manifest (object or string), rendered into a ConfigMap |
| `manifest.existingConfigMap` | | ConfigMap with the manifest instead |
| `manifest.file` | `tenant.yaml` | Key of the manifest in the ConfigMap |
| `credentials.existingSecret` | | Secret with the tenant credentials (required) |
| `credentials.keys.*` | see above | Key of each `C8Y_*` variable in the Secret |
| `sops.existingSecret`, `sops.key` | , `age.key` | Secret with the sops age key |
| `extraArgs` | `[]` | Arguments of every run |
| `extraEnv`, `extraEnvFrom` | `[]` | Extra environment of the container |
| `data.mountPath`, `data.volume` | `/data`, emptyDir | Volume for the report and generated values |
| `report.enabled`, `report.file` | `false`, `report.json` | Also write the report to `data.mountPath` |
| `job.enabled` | `true` | Run a Job on install and upgrade |
| `job.hook` | `true` | Run the Job as a Helm hook |
| `job.extraArgs` | `[]` | Arguments of the Job only |
| `job.backoffLimit` | `1` | Pod retries |
| `job.activeDeadlineSeconds` | `1800` | Time limit of the Job |
| `job.ttlSecondsAfterFinished` | `null` | Delete the finished Job after this time |
| `cronJob.enabled` | `false` | Create a CronJob |
| `cronJob.schedule`, `cronJob.timeZone` | `0 3 * * *`, | Schedule |
| `cronJob.driftCheck` | `true` | Run with `--dry --fail-on-change` |
| `cronJob.extraArgs` | `[]` | Arguments of the CronJob only |
| `cronJob.*` | | `suspend`, `concurrencyPolicy` (`Forbid`), `startingDeadlineSeconds`, history limits, `backoffLimit` (0), `activeDeadlineSeconds`, `ttlSecondsAfterFinished` |
| `serviceAccountName` | | ServiceAccount of the pod |
| `automountServiceAccountToken` | `false` | The pod doesn't use the Kubernetes API |
| `podAnnotations`, `podLabels` | `{}` | Pod metadata |
| `podSecurityContext`, `securityContext` | non-root, read-only root, no capabilities | Security contexts |
| `tmp.sizeLimit` | `2Gi` | Size limit of `/tmp` |
| `resources` | 100m/128Mi requests, 512Mi memory limit | Container resources |
| `nodeSelector`, `tolerations`, `affinity`, `priorityClassName` | | Scheduling |

`values.schema.json` validates the values, so a misspelled value fails `helm install` instead of being ignored.
