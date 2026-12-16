# Custom Resource Field Reference

The `WeightsAndBiases` CR (v2) defines the desired state of a W&B deployment. The operator reconciles this CR into actual Kubernetes resources.

## API Version & Kind

```yaml
apiVersion: apps.wandb.com/v2
kind: WeightsAndBiases
```

WSM's built-in template disables internal service authentication. When a supplied YAML file omits `spec.wandb.internalServiceAuth.enabled`, beta.10 admission enables it. Set the field explicitly to keep the same behavior across both paths.

## Managed infrastructure

An omitted or empty MySQL, Redis, ClickHouse or object store map gets a managed `default` instance. A nonempty map must include `default`. Set additional named instances in YAML. Explicit exporter settings on named entries are preserved. Kafka is managed by the Operator.

The Operator enables `spec.wandb.bucketProxy` for managed default storage. External default storage respects the supplied value. WSM rejects managed size and copy flags for an external default bucket. With managed storage, those flags work even if the file omits the storage section. The Operator rejects negative copy counts. With an explicit replica count, the maximum number of extra copies is one less than that count. Zero leaves replication to the server manifest or Operator defaults.

## Top-Level Fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `metadata.name` | string | Yes | Name of the W&B instance |
| `metadata.namespace` | string | Yes | Kubernetes namespace |
| `spec.size` | string | No | Deployment size: `dev`, `micro`, `small`, `medium`, `large`, `xlarge`, `xxlarge` |
| `spec.retentionPolicy.onDelete` | string | No | `detach` (leave infrastructure running) or `purge` (delete all managed resources) |
| `spec.wandb` | object | Yes | Core W&B application configuration |
| `spec.networking` | object | Yes | Networking and TLS configuration |
| `spec.global` | object | No | Settings shared across all managed components (image registry, custom CA trust, forward proxy) |
| `spec.mysql` | map[string]object | No | MySQL instances keyed by instance name (reserved key `default`) |
| `spec.redis` | map[string]object | No | Redis instances keyed by instance name (reserved key `default`) |
| `spec.kafka` | object | No | Kafka configuration (single instance; not keyed) |
| `spec.objectStore` | map[string]object | No | Object store instances keyed by instance name (reserved key `default`) |
| `spec.clickhouse` | map[string]object | No | ClickHouse instances keyed by instance name (reserved key `default`) |
| `spec.adminConsoleEnabled` | bool | No | Enable the admin console. Defaults to `true`; disable with `--admin-console=false` |
| `spec.supportBundle` | object | No | Support-bundle collector template (operator `2.0.0-beta.9`+); see below |

---

## `spec.supportBundle`

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `enabled` | bool | `true` | Install the suspended `<name>-support-bundle-collector` CronJob that `wsm support-bundle create` runs. Set with `wsm support-bundle --enabled=true\|false`. When `false`, the operator waits for a running collection, then removes the CronJob, its RBAC, and collection Jobs; uploaded bundles are kept |
| `version` | string | Operator's pinned Lumen version | Collector image tag override |

If a GitOps tool (Argo CD, Flux) manages the CR, set `spec.supportBundle.enabled` in its manifest instead; it will revert changes made with `wsm support-bundle --enabled`.

---

## `spec.wandb`

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `hostname` | string | `http://localhost:8080` | External URL for accessing W&B |
| `version` | string | Built-in stable | Server manifest version (e.g., `0.86.0`; must be at least `0.80.0`) |
| `license` | string | — | W&B license string |
| `features` | map[string]bool | `{}` | Feature flags |
| `internalServiceAuth.enabled` | bool | `false` | Enable internal service authentication |
| `oidc.clientId` / `oidc.clientSecret` / `oidc.issuerUrl` / `oidc.authMethod` | secretKeyRef | — | OIDC settings sourced from a Secret key (`--oidc-*` flags) |
| `oidc.sessionLength` | string | — | OIDC session length, e.g. `720h` (`--oidc-session-length`) |
| `security.*` | bool | operator default | Security toggles: `allowUserTeamCreation`, `disableCodeSaving`, `allowAnonymousPublicProjects`, `disableSSOProvisioning`, `insecureAllowAPIKeyAdminAccess`, `hideUpgradeBanner` (`--security-*` flags) |
| `retention.artifactGarbageCollection` | bool | — | Enable artifact garbage collection (`--artifact-gc`) |
| `retention.dataRetentionPeriod` | string | — | Data retention period, e.g. `720h`; units `h`/`m`/`s` (`--data-retention-period`) |
| `notifications.email.sink` | value-or-secret | — | Email sink URL (`--email-sink`, a Secret ref) |
| `notifications.email.smtp.*` | value-or-secret | — | SMTP `host`/`port`/`username` (literals) and `password` (a Secret ref) (`--smtp-*`) |
| `notifications.slack.clientId` / `clientSecret` | value-or-secret | — | Slack client ID (literal) and secret (a Secret ref) (`--slack-client-id` / `--slack-client-secret`) |

---

## `spec.networking`

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `mode` | string | `gateway` | WSM defaults to `gateway` for a fresh deployment. For a file with a routing block, set `ingress` or `gateway` explicitly. To disable routing, set `mode: ""` and omit both routing blocks |
| `gatewayAPI` | object | — | Gateway API configuration (when `mode: gateway`) |
| `ingress` | object | — | Ingress configuration (when `mode: ingress`) |
| `tls` | object | — | TLS/SSL configuration |

### `spec.networking.gatewayAPI`

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `gateway.managed` | bool | `true` | WSM creates a managed Gateway by default. For an external Gateway set `managed: false` and provide `gatewayRef.name` |
| `gateway.gatewayClassName` | string | `nginx` | Gateway class name |
| `gateway.infrastructureAnnotations` | map[string]string | — | Provider-specific annotations for the Gateway service |

### `spec.networking.ingress`

| Field | Type | Description |
|-------|------|-------------|
| `ingressClassName` | string | Required even for an externally managed Ingress |
| `managed` | bool | Defaults to true. Set false to provide your own Ingress |
| `name` | string | Override the generated Ingress resource name (defaults to the CR name) |

### `spec.networking.tls`

| Field | Type | Description |
|-------|------|-------------|
| `secretName` | string | Name of the Kubernetes Secret containing the TLS certificate |
| `certManager.issuer` | string | Name of a namespaced cert-manager `Issuer` in the CR's namespace (`cert-manager.io/issuer` annotation) |
| `certManager.clusterIssuer` | string | Name of a cert-manager `ClusterIssuer` (`cert-manager.io/cluster-issuer` annotation). Set this **or** `issuer`, not both |

---

## `spec.global`

Settings shared across all managed components. `wsm` sets these only when the
corresponding flag is provided; an empty `spec.global` is omitted from the CR.

| Field | Type | Description |
|-------|------|-------------|
| `imageRegistry` | string | Prepend this registry to every container image path. Set it with `--cr-set spec.global.imageRegistry=<host>` (the `--image-registry` flag is deprecated). Not used by `--mirror-registry`; see [on-prem](../deployment/on-prem.md) |
| `customCACerts` | []string | PEM-encoded CA certificates to trust in W&B workloads (`--custom-ca-cert-file`, repeatable) |
| `caCertsConfigMap` | string | Name of a ConfigMap holding CA certificates to trust (`--custom-ca-configmap`) |
| `imagePullSecrets` | []object | `dockerconfigjson` Secret references for private-registry image pulls (`--image-pull-secret`, repeatable) |
| `proxy.httpProxy` | object | Forward proxy for HTTP egress: `value` (literal URL, `--proxy-http-url`) or `valueFrom.secretKeyRef` (`--proxy-http-secret`, for a credentialed URL) |
| `proxy.httpsProxy` | object | Forward proxy for HTTPS egress (`--proxy-https-url` / `--proxy-https-secret`) |
| `proxy.noProxy` | []string | Extra `NO_PROXY` entries appended to the operator's in-cluster exclusions (`--no-proxy`, repeatable) |

---

> **Instance keying.** `spec.mysql`, `spec.redis`, `spec.objectStore`, and
> `spec.clickhouse` are maps keyed by instance name. `wsm` writes a single
> instance under the reserved key `default`. `spec.kafka` is a single object and
> is **not** keyed. When authoring a `--cr-file`, nest each infra block under its
> instance key (see the Complete Example).

## `spec.mysql.<instance>`

| Field | Type | Description |
|-------|------|-------------|
| `managedMysql` | object | Configuration for operator-managed MySQL |
| `managedMysql.telemetry.enabled` | bool | Enable MySQL telemetry (default `true`; `--observability-mode off` disables) |
| `externalMysql` | object | (Alternative) External MySQL connection details |

---

## `spec.redis.<instance>`

| Field | Type | Description |
|-------|------|-------------|
| `managedRedis` | object | Configuration for operator-managed Redis |
| `managedRedis.telemetry.enabled` | bool | Enable Redis telemetry (default `true`; `--observability-mode off` disables) |
| `externalRedis` | object | (Alternative) External Redis connection details |

---

## `spec.kafka`

| Field | Type | Description |
|-------|------|-------------|
| `managedKafka` | object | Configuration for operator-managed Kafka |
| `managedKafka.telemetry.enabled` | bool | Enable Kafka telemetry (default `true`; `--observability-mode off` disables) |
| `managedKafka.serviceAccount` | object | ServiceAccount for the Kafka pods — set `annotations` for IRSA / GKE Workload Identity, `serviceAccountName` / `create` to reuse an existing identity. No dedicated flag; use `--cr-file` (dotted annotation keys) or `--cr-set …serviceAccount.serviceAccountName=…` |

---

## `spec.objectStore.<instance>`

| Field | Type | Description |
|-------|------|-------------|
| `managedObjectStore` | object | Configuration for operator-managed object storage |
| `managedObjectStore.telemetry.enabled` | bool | Enable object store telemetry (default `true`; `--observability-mode off` disables) |
| `managedObjectStore.copies` | int | Replica copies for managed object storage (`--objectstore-copies`); operator default when unset |
| `externalObjectStore` | object | (Alternative) External S3/GCS/Azure Blob connection details |

---

## `spec.clickhouse.<instance>`

| Field | Type | Description |
|-------|------|-------------|
| `managedClickhouse` | object | Configuration for operator-managed ClickHouse |
| `managedClickhouse.telemetry.enabled` | bool | Enable ClickHouse telemetry (default `true`; `--observability-mode off` disables) |
| `managedClickhouse.serviceAccount` | object | ServiceAccount for the ClickHouse pods — `annotations` for IRSA / GKE Workload Identity, `serviceAccountName` / `create` to reuse an existing identity. Same authoring path as Kafka (see above) |
| `externalClickhouse` | object | (Alternative) External ClickHouse connection details |

---

## Complete Example

```yaml
apiVersion: apps.wandb.com/v2
kind: WeightsAndBiases
metadata:
  name: wandb
  namespace: wandb
spec:
  size: medium
  retentionPolicy:
    onDelete: detach
  wandb:
    hostname: https://wandb.example.com
    version: "0.83.1"
    license: "YOUR_LICENSE_HERE"
    features:
      artifacts: true
    internalServiceAuth:
      enabled: false
  networking:
    mode: gateway
    gatewayAPI:
      gateway:
        managed: true
        gatewayClassName: nginx
        infrastructureAnnotations:
          service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing
    tls:
      secretName: wandb-tls-secret
      certManager:
        issuer: letsencrypt-prod
  mysql:
    default:
      managedMysql:
        telemetry:
          enabled: true
  redis:
    default:
      managedRedis:
        telemetry:
          enabled: true
  kafka:
    managedKafka:
      telemetry:
        enabled: true
  objectStore:
    default:
      managedObjectStore:
        telemetry:
          enabled: true
  clickhouse:
    default:
      managedClickhouse:
        telemetry:
          enabled: true
```
