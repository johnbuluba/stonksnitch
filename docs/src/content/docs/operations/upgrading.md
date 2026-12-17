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
| a release `X.Y.Z` | image `ghcr.io/johnbuluba/stonksnitch:X.Y.Z`, `:X.Y` and `:latest`; chart `oci://ghcr.io/johnbuluba/charts/stonksnitch` version `X.Y.Z` |
| the tip of `main` | image `ghcr.io/johnbuluba/stonksnitch:edge` and `:sha-<commit>` |

## Going back

The stored broker answers are never changed by an upgrade, so the data that matters is
safe. Going back to an older image may need its database migrations rolled back first
(`stonksnitch migrate down`, run with the **newer** version). Taking a database backup
before an upgrade is the simpler safety net.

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

The chart is verified the same way under `ghcr.io/johnbuluba/charts/stonksnitch:X.Y.Z`.
Flux does it with `verify.provider: cosign` on the `OCIRepository`.

Releases up to 0.8.0 were made while the repository was private and are not signed.
