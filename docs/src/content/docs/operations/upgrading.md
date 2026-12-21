---
title: Upgrading and releases
description: How versions work, how to upgrade, and how to verify a release.
---

## Upgrading

1. Read the [release notes](https://github.com/johnbuluba/stonksnitch/releases) of the
   versions you are skipping.
2. Change the image tag (or the chart version) and restart.

That is all: **database migrations are applied by the service at start**.

When an upgrade improves how broker answers are read, the normalised data is built
again from the stored answers, automatically. While that runs, the status page says
the figures are being rebuilt and data answers carry the header
`X-Stonksnitch-Rebuilding: true`. Nothing is fetched from the brokers again for this.

:::caution[Below 1.0]
While the version is below 1.0, **a minor version (0.x) may change the API or the
configuration**. Such changes are marked as breaking in the release notes. Pin an
exact version if you have scripts or dashboards that depend on the API.
:::

## Versions

Versions follow [Semantic Versioning](https://semver.org). The image, the chart and
the chart's `appVersion` always carry the same version.

| You get | Where |
|---|---|
| a release `X.Y.Z` | image `ghcr.io/johnbuluba/stonksnitch:X.Y.Z`, signed before it is tagged; `:X.Y` and `:latest` move to it when it is the highest version; chart `oci://ghcr.io/johnbuluba/charts/stonksnitch` version `X.Y.Z`, also signed before it is tagged |
| the tip of `main` | image `ghcr.io/johnbuluba/stonksnitch:edge` and `:sha-<commit>` |

## Going back

An older version may not start on a database that a newer one has already migrated.
The dependable way back is a **database backup taken before the upgrade**: restore it
and run the older image. The stored broker answers themselves are never changed by an
upgrade.

## Checking a release

Every released image and chart is signed by the release workflow itself, with
[cosign](https://docs.sigstore.dev) in keyless mode: there is no key that could be
stolen. The image also carries a build provenance attestation and an SBOM.

```sh
cosign verify ghcr.io/johnbuluba/stonksnitch:X.Y.Z \
  --certificate-identity-regexp '^https://github.com/johnbuluba/stonksnitch/\.github/workflows/release\.yml@refs/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

gh attestation verify oci://ghcr.io/johnbuluba/stonksnitch:X.Y.Z --repo johnbuluba/stonksnitch
```

Use cosign 3 or newer. The signatures are stored the way cosign 3 writes them, and
cosign 2 answers "no signatures found" for them.

The chart is verified the same way under `ghcr.io/johnbuluba/charts/stonksnitch:X.Y.Z`.
Flux does it with `verify.provider: cosign` on the `OCIRepository`.

Releases up to 0.8.0 were made while the repository was private and are not signed.
