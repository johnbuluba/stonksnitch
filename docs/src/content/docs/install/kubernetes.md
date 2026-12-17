---
title: Kubernetes (Helm)
description: Install stonksnitch on Kubernetes with the Helm chart.
---

A Helm chart is published next to the image, as an OCI artifact:
`oci://ghcr.io/johnbuluba/charts/stonksnitch`. The chart, the image and the chart's
`appVersion` always carry the same version.

You need a PostgreSQL database (16 or newer) the pod can reach.

## 1. Create the Secret

The chart does not create secrets. It takes the name of a Secret you made, and turns
each of its keys into an environment variable of the pod:

```sh
kubectl create secret generic stonksnitch \
  --from-literal=STONKSNITCH_DATABASE__URL='postgres://user:password@host:5432/stonksnitch' \
  --from-literal=STONKSNITCH_API__READ_TOKEN='choose-a-long-random-string' \
  --from-literal=STONKSNITCH_API__ADMIN_TOKEN='choose-another-one' \
  --from-literal=IBKR_FLEX_TOKEN='...'
```

Broker keys go in under whatever variable names your connections refer to (see
[Connections](/stonksnitch/configuration/connections/)). In a GitOps setup, create
this Secret with your usual tool (SOPS, Sealed Secrets, External Secrets).

## 2. Write the values

`config` in the values is the same as the
[config file](/stonksnitch/configuration/overview/); the chart renders it into a
ConfigMap. Only `listen` is set by the chart.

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

## 3. Install

```sh
helm install stonksnitch oci://ghcr.io/johnbuluba/charts/stonksnitch -f values.yaml
```

Then look at the status page:

```sh
kubectl port-forward svc/stonksnitch 8080:8080
# http://localhost:8080/
```

## Chart values

| Value | Default | Meaning |
|---|---|---|
| `existingSecret` | — | name of the Secret whose keys become environment variables; **required** |
| `config` | see above | the stonksnitch configuration |
| `image.repository`, `image.tag`, `image.pullPolicy` | the released image, the chart's version, `IfNotPresent` | which image to run |
| `extraEnv` | `[]` | extra environment variables (`name`/`value` or `name`/`valueFrom`) |
| `service.type`, `service.port` | `ClusterIP`, `8080` | the Service for the page, the API, the probes and `/metrics` |
| `serviceMonitor.enabled` | `false` | create a ServiceMonitor (Prometheus Operator); also `interval`, `scrapeTimeout`, `labels` |
| `prometheusRule.enabled` | `false` | create a PrometheusRule with the project's [alerts](/stonksnitch/operations/monitoring/); also `labels` |
| `resources` | requests 20m CPU and 64Mi, limit 512Mi | the service normally uses a few tens of MiB; the limit leaves room for reading one large broker statement |
| `podAnnotations`, `podLabels` | `{}` | change an annotation to restart the pod after the Secret changed |
| `podSecurityContext`, `securityContext` | non-root user 65532, read-only root filesystem, no capabilities | hardening; the service needs no writable disk |
| `nodeSelector`, `tolerations`, `affinity`, `imagePullSecrets`, `nameOverride`, `fullnameOverride` | empty | the usual |

The chart creates no Ingress or HTTPRoute. Expose the Service the way your cluster
does it, and read [Security](/stonksnitch/operations/security/) first: the service is
meant to stay behind a VPN or an authenticating proxy.

## After changing the Secret

A pod reads its environment once, at start. After you change a key in the Secret,
restart the pod:

```sh
kubectl rollout restart deployment/stonksnitch
```

## With Flux

An `OCIRepository` pointing at the chart and a `HelmRelease` with the values above is
all it takes. Flux can also verify the chart's signature; see
[Upgrading and releases](/stonksnitch/operations/upgrading/#checking-a-release).
