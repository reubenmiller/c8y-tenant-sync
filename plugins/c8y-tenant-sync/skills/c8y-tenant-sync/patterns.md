# Patterns for external assets

Back to [SKILL.md](SKILL.md). Every snippet is a complete manifest which matches the schema (the `include` snippet also needs the files it names). Check the fields of a section with `c8y tenant-sync schema --section <name> -o text` before you add more.

## Software from the latest GitHub release

The release tag is the version when the filename has none. `assets` are glob patterns matched against the asset names.

```yaml
software:
  - source:
      github:
        repo: thin-edge/thin-edge.io
        release: latest # or latest-3, all, or a tag such as 1.4.0
        assets: ["*_arm64.deb", "*_amd64.deb"]
```

A private repository needs a token. Take it from the environment, never inline:

```yaml
software:
  - source:
      github:
        repo: example-org/private-agent
        assets: ["*.deb"]
        tokenFrom: {env: GITHUB_TOKEN}
```

## An explicit software version

```yaml
software:
  - name: tedge
    version: latest
    type: apt # devices install it from their package repository
```

## Firmware from a URL

An explicit entry declares one version by name and version, with an optional url:

```yaml
firmware:
  - name: vendor-os
    version: 3.1.0
    deviceType: vendor-gateway
    url: https://example.com/firmware/vendor-os-3.1.0.swu
```

## Firmware from GitHub

Firmware from GitHub is linked by URL by default (`linkOnly: true`): devices download it from GitHub, so the repository must be public. For a private repository, upload the images to Cumulocity with `linkOnly: false` and a token:

```yaml
firmware:
  - name: tedge-rugix-pi
    deviceType: rugix-pi
    source:
      github:
        repo: thin-edge/tedge-rugix-image
        release: latest-5 # the five most recent releases
        assets: ["*.img.xz"]
  - name: private-image
    deviceType: my-gateway
    source:
      github:
        repo: example-org/private-image
        assets: ["*.swu"]
        linkOnly: false
        tokenFrom: {env: GITHUB_TOKEN}
```

## Files from a file server (named sources)

Declare the server and its credentials once under `sources`, then refer to it with `source.http.from`. The password comes from the environment:

```yaml
sources:
  artifacts:
    http:
      baseUrl: https://artifacts.example.com/c8y/
      username: ${ARTIFACTS_USER}
      passwordFrom: {env: ARTIFACTS_PASSWORD}
microservices:
  - name: my-service
    source:
      http:
        from: artifacts
        path: microservices/my-service-1.2.0.zip
```

## Packages from Cloudsmith

The name, version and architecture come from the package metadata:

```yaml
software:
  - source:
      cloudsmith:
        repo: thinedge/tedge-release
        packages: [tedge, tedge-agent]
        formats: [deb]
        architectures: [arm64, amd64]
        version: latest
```

## UI extensions and web applications

```yaml
extensions:
  - name: my-widget-plugin
    source:
      github:
        repo: example-org/my-widget-plugin
        assets: ["*.zip"]
applications:
  - name: cockpit
    extensions:
      - my-widget-plugin
```

## Device profiles which follow the latest version

`versionSelector` picks the version from the tenant by semver on every run:

```yaml
deviceProfiles:
  - name: rpi4-latest
    deviceType: raspberrypi4-64
    firmware:
      name: core-image-tedge-raspberrypi4-64
      versionSelector: latest
    software:
      - name: tedge
        type: apt
        versionSelector: ^1.6
```

## Secrets in tenant options and users

```yaml
tenantOptions:
  - category: integration
    key: api.secret
    valueFrom: {env: INTEGRATION_SECRET}
users:
  - userName: svc-monitoring
    email: svc-monitoring@example.com
    passwordFrom: {generate: svc-monitoring-password} # stored in tenant.secrets.yaml
```

## Target tenants

Adding or changing `targets` needs the user's approval (safety rule 3). Keep the selection small and explicit:

```yaml
targets:
  tenants: [t12345, customer-a.example.com]
tenantOptions:
  - category: configuration
    key: my.setting
    value: "true"
```

## Shared base files

`include` merges other manifests before the content of this file. List sections are concatenated; entries with the same identity in a later file win:

```yaml
include:
  - base/common.yaml
  - path: local-overrides.yaml
    optional: true
```

## A scheduled drift check in CI

Run `c8y tenant-sync run tenant.yaml --dry --fail-on-change --report report.json` on a schedule. Remember that list-only sections always show `planned` in a dry run (see [reference.md](reference.md#what-a-dry-run-compares)). The [GitHub Actions guide](https://github.com/reubenmiller/c8y-tenant-sync/blob/main/docs/github-actions.md) has a complete workflow with a preview on pull requests, an apply on `main` and a nightly drift check.
