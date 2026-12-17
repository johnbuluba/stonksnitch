# stonksnitch

Read-only, self-hosted gateway to your broker accounts: it collects positions, cash,
totals and transactions from Interactive Brokers, Freedom24, eToro and Trading 212
into PostgreSQL and shows them in one place (status page, JSON/CSV API, Grafana).

Full documentation: <https://johnbuluba.github.io/stonksnitch/> — the
[Kubernetes install guide](https://johnbuluba.github.io/stonksnitch/install/kubernetes/)
walks through everything below in detail.

## Requirements

- Kubernetes 1.25 or newer
- A PostgreSQL database (not part of this chart)
- A Secret holding the database URL, the API tokens and your broker keys

## Install

Create the Secret. Its keys become environment variables of the pod:

```sh
kubectl create secret generic stonksnitch \
  --from-literal=STONKSNITCH_DATABASE__URL='postgres://user:password@host:5432/stonksnitch' \
  --from-literal=STONKSNITCH_API__READ_TOKEN='a-long-random-string' \
  --from-literal=STONKSNITCH_API__ADMIN_TOKEN='another-long-random-string' \
  --from-literal=IBKR_FLEX_TOKEN='your-flex-token'
```

Write a `values.yaml`. Broker keys are never written here: `secrets` maps a key's name
to the **name** of a variable in the Secret.

```yaml
existingSecret: stonksnitch
config:
  base_currency: EUR
  connections:
    - name: ibkr
      kind: ibkr
      settings:
        query_id: "123456"
      secrets:
        token: IBKR_FLEX_TOKEN
```

Install:

```sh
helm install stonksnitch oci://ghcr.io/johnbuluba/charts/stonksnitch -f values.yaml
```

The service listens on port 8080 (status page, API, probes, `/metrics`). The chart
creates no Ingress or HTTPRoute; expose the Service the way your cluster does.

## Values

| Value | Default | Meaning |
|---|---|---|
| `existingSecret` | `""` | **Required.** Secret whose keys become the pod's environment. |
| `config` | see `values.yaml` | The application's configuration; see [Settings](https://johnbuluba.github.io/stonksnitch/configuration/settings/). |
| `config.connections` | `[]` | One entry per login at a broker; see [Brokers](https://johnbuluba.github.io/stonksnitch/brokers/). |
| `image.repository` | `ghcr.io/johnbuluba/stonksnitch` | Image repository. |
| `image.tag` | chart `appVersion` | Image tag. |
| `service.type` / `service.port` | `ClusterIP` / `8080` | The Service. |
| `serviceMonitor.enabled` | `false` | Create a ServiceMonitor (Prometheus Operator). |
| `prometheusRule.enabled` | `false` | Create the alert rules (Prometheus Operator). |
| `extraEnv` | `[]` | Extra environment variables. |

`values.yaml` documents every value.

## Verify the chart and the image

Both are signed with [cosign](https://docs.sigstore.dev/) by the release workflow,
without a stored key:

```sh
cosign verify ghcr.io/johnbuluba/charts/stonksnitch:<version> \
  --certificate-identity-regexp '^https://github.com/johnbuluba/stonksnitch/\.github/workflows/release\.yml@refs/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

See [Upgrading and verifying](https://johnbuluba.github.io/stonksnitch/operations/upgrading/).
