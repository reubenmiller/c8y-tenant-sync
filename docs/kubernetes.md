# Container image and Kubernetes

tenant-sync is published as a container image, for CI systems which run jobs in containers and for Kubernetes. The [example Helm chart](../charts/tenant-sync/README.md) runs it as a Job and replaces a [microservice-deployer](https://github.com/Cumulocity-IoT/microservice-deployer) (MSD) HelmRelease.

## The image

```text
ghcr.io/reubenmiller/c8y-tenant-sync:<version>
```

- Tags: the version (`0.16.0`), the minor version (`0.16`, the newest patch release) and `latest`. Pre-releases are only tagged with their version. Pin a version, or a digest, so a new release doesn't change what your job does.
- Platforms: `linux/amd64` and `linux/arm64`.
- The entrypoint is the `c8y-tenant-sync` binary, so the arguments are the same as after `c8y tenant-sync`: `docker run IMAGE run tenant.yaml`.
- It reads the session from the `C8Y_*` variables (see [Session and authentication](../README.md#session-and-authentication)): `C8Y_HOST`, `C8Y_USER` (or `C8Y_USERNAME`), `C8Y_PASSWORD`, an optional `C8Y_TENANT`, or `C8Y_TOKEN`.
- It also contains [go-c8y-cli](https://goc8ycli.netlify.app/) (`c8y`) with the extension registered, for [hooks](../README.md#hooks) and [commands](../README.md#commands-1) which call `c8y`, [sops](sops.md) for encrypted manifests, `sh` and `jq`.
- It runs as the non-root user `10001` from `/work`, and needs no TTY.
- It writes only to `/tmp` (work files, such as downloaded binaries) and to the paths of `--report` and `--secrets-file`. With a read-only root filesystem, mount a writable `/tmp`.

## docker run

```sh
docker run --rm \
  --read-only --tmpfs /tmp \
  --user "$(id -u):$(id -g)" \
  -v "$PWD:/work" \
  -e C8Y_HOST -e C8Y_USER -e C8Y_PASSWORD \
  ghcr.io/reubenmiller/c8y-tenant-sync:0.16.0 \
  run tenant.yaml --dry --report report.json
```

- `-v "$PWD:/work"` mounts the folder with the manifest. `--user` lets the run write the report and the [secrets file](../README.md#generated-values) into it as your user.
- `-e NAME` passes a variable from your shell; `--env-file` reads them from a file.
- For an age encrypted manifest, add `-e SOPS_AGE_KEY` (or mount the key file and set `SOPS_AGE_KEY_FILE`).
- A manifest from stdin needs no mount: `docker run --rm -i ... IMAGE run - < tenant.yaml`.

## GitHub Actions

[setup-go-c8y-cli](github-actions.md) installs `c8y` and the extension on the runner, and is the simplest way in GitHub Actions. To use the image instead, run it in a step:

```yaml
jobs:
  apply:
    runs-on: ubuntu-latest
    environment: production
    steps:
      - uses: actions/checkout@v6
      - name: Apply the manifest
        env:
          C8Y_HOST: ${{ vars.C8Y_HOST }}
          C8Y_USER: ${{ secrets.C8Y_USER }}
          C8Y_PASSWORD: ${{ secrets.C8Y_PASSWORD }}
        run: |
          docker run --rm --user "$(id -u):$(id -g)" \
            -v "$PWD:/work" \
            -v "$GITHUB_STEP_SUMMARY:/tmp/summary.md" \
            -e GITHUB_ACTIONS -e GITHUB_STEP_SUMMARY=/tmp/summary.md \
            -e C8Y_HOST -e C8Y_USER -e C8Y_PASSWORD \
            ghcr.io/reubenmiller/c8y-tenant-sync:0.16.0 \
            run tenant.yaml --report report.json
```

Mounting the step summary file and passing `GITHUB_ACTIONS` and `GITHUB_STEP_SUMMARY` puts the Markdown report in the job summary, as on the runner.

## GitLab CI

GitLab runs the job script in the image, so reset the entrypoint:

```yaml
# .gitlab-ci.yml
variables:
  TENANT_SYNC_IMAGE: ghcr.io/reubenmiller/c8y-tenant-sync:0.16.0

.tenant-sync:
  image:
    name: $TENANT_SYNC_IMAGE
    entrypoint: [""]
  # C8Y_HOST, C8Y_USER and C8Y_PASSWORD are masked CI/CD variables, scoped to the environment
  artifacts:
    when: always
    paths: [report.json, report.md]

preview:
  extends: .tenant-sync
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
  environment:
    name: production
    action: prepare
  script:
    - c8y-tenant-sync validate tenant.yaml
    - c8y-tenant-sync run tenant.yaml --dry --report report.json --report report.md

apply:
  extends: .tenant-sync
  rules:
    - if: $CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH
  environment: production
  script:
    - c8y-tenant-sync run tenant.yaml --retry-failed 2 --report report.json --report report.md

drift:
  extends: .tenant-sync
  rules:
    - if: $CI_PIPELINE_SOURCE == "schedule"
  environment:
    name: production
    action: verify
  script:
    - c8y-tenant-sync run tenant.yaml --dry --fail-on-change --report report.md
```

- `c8y tenant-sync ...` works in the same way, if your scripts already use it.
- The image runs as user `10001`. If it can't write the reports into the build folder, run the job as the folder's owner with [`image:docker:user`](https://docs.gitlab.com/ci/yaml/#imagedocker).

## Kubernetes

The [example Helm chart](../charts/tenant-sync/README.md) runs the image:

- as a Job on every install and upgrade of the release, as a Helm hook, so `helm upgrade` waits for the run and fails when it fails;
- optionally as a CronJob, which checks for drift (`--dry --fail-on-change`) or applies the manifest again on a schedule.

The manifest comes from the values or an existing ConfigMap, the credentials from an existing Secret, and the run report goes to the pod log. The chart README lists the values.

### Why a Job and not an operator

tenant-sync compares the tenant with the manifest on each run and only changes what differs, so a run is a reconciliation. A Job applies a new manifest when the release changes, and a CronJob repeats the check on a schedule, which covers periodic reconciliation and drift alerts without a controller, CRDs or RBAC to maintain. Failed runs show up as failed Jobs, which existing alerts on Jobs (e.g. kube-state-metrics' `kube_job_status_failed`) pick up.

### Flux

The chart is not in a chart repository, so Flux takes it from the Git repository at a release tag. Keep the manifest in a ConfigMap and pass it with `valuesFrom`, so a change of the manifest changes the values and Flux upgrades the release, which runs the Job:

```yaml
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata:
  name: c8y-tenant-sync
  namespace: flux-system
spec:
  interval: 1h
  url: https://github.com/reubenmiller/c8y-tenant-sync
  ref:
    tag: v0.16.0
  ignore: |
    /*
    !/charts/
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: tenant-sync
  namespace: c8y-prod
spec:
  interval: 1h
  # Longer than job.activeDeadlineSeconds: the release waits for the Job
  timeout: 35m
  chart:
    spec:
      chart: ./charts/tenant-sync
      sourceRef:
        kind: GitRepository
        name: c8y-tenant-sync
        namespace: flux-system
  valuesFrom:
    # The manifest, as a string
    - kind: ConfigMap
      name: tenant-manifest
      valuesKey: tenant.yaml
      targetPath: manifest.content
  values:
    credentials:
      existingSecret: c8y-credentials
    extraArgs: [--retry-failed, "2", --wait, deferred]
    cronJob:
      enabled: true
      schedule: "0 3 * * *"
      driftCheck: true
```

```yaml
# kustomization.yaml
resources:
  - helmrelease.yaml
configMapGenerator:
  - name: tenant-manifest
    files: [tenant.yaml]
generatorOptions:
  disableNameSuffixHash: true
```

Create the `c8y-credentials` Secret with your secret tooling, e.g. a SOPS encrypted Secret decrypted by Flux, or an External Secrets `ExternalSecret`. It needs the keys `C8Y_HOST`, `C8Y_USER` and `C8Y_PASSWORD` (and optionally `C8Y_TENANT`), or other keys mapped with `credentials.keys`.

A failed run fails the release. Flux tries again at the next `interval`, or when the manifest or values change.

## Moving from a microservice-deployer HelmRelease

1. Collect the variables which the MSD release passes to its container, from its values or from the rendered Job (`kubectl get job <name> -o yaml`), in an env file. Leave out the tenant credentials (`HOST_NAME`, `USERNAME`, `PASSWORD`):

   ```sh
   # msd.env
   RESOURCE_BASE_URL=https://artifacts.example.com/c8y/
   MICROSERVICE_URLS_STRING=sag/oee/10.17.0.0.40/kubernetes-images/oee-bundle.zip
   MANIFEST_OVERRIDES={"oee-bundle": {"resources": {"memory": "4Gi"}}}
   ```

2. Write a manifest from it with [`import msd`](../README.md#importing-a-microservice-deployer-configuration), and review the warnings it prints:

   ```sh
   docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/work" \
     ghcr.io/reubenmiller/c8y-tenant-sync:0.16.0 \
     import msd --env-file msd.env --output-file tenant.yaml
   ```

3. Preview it against the tenant, which should show only what MSD would change:

   ```sh
   docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/work" \
     -e C8Y_HOST -e C8Y_USER -e C8Y_PASSWORD -e RESOURCE_USER -e RESOURCE_PASSWORD \
     ghcr.io/reubenmiller/c8y-tenant-sync:0.16.0 run tenant.yaml --dry
   ```

4. Create a Secret with `C8Y_HOST` (the URL, including `https://`), `C8Y_USER` and `C8Y_PASSWORD`. A source with credentials reads them from the environment (`RESOURCE_USER`, `RESOURCE_PASSWORD` above), so pass them with `extraEnv` from a Secret:

   ```yaml
   extraEnv:
     - name: RESOURCE_USER
       valueFrom: {secretKeyRef: {name: artifact-repository, key: username}}
     - name: RESOURCE_PASSWORD
       valueFrom: {secretKeyRef: {name: artifact-repository, key: password}}
   ```

5. Replace the MSD HelmRelease with the [tenant-sync HelmRelease](#flux), with `tenant.yaml` in the `tenant-manifest` ConfigMap. MSD flags map to tenant-sync arguments: `RETRY_NUMBER` to `--retries`, `WAITING_TIME` to `--wait`, `FORCE_UPLOAD` to `--force`. Pipelines which read MSD's exit codes read the [run report](../README.md#moving-from-the-microservice-deployer) instead.
