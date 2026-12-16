# Command Reference

Complete reference for all `wsm` commands, flags, and options.

---

## Global Flags

WSM commands do not have top-level persistent flags. Each command family defines its own flags.

---

## `wsm deploy-v2`

Deploys the W&B operator (v2) and W&B instances.

### `wsm deploy-v2 operator`

Deploys the W&B operator and its dependencies (cert-manager, nginx-gateway-fabric). This is **phase 1**; it does **not** create the W&B instance — run `wsm deploy-v2 wandb deploy` (phase 2) afterward.

```bash
wsm deploy-v2 operator [flags]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--setup-k8s-cluster` | `false` | Create a Kind cluster before deploying |
| `--cluster-name` | `kind` | Name of the Kind cluster (used with `--setup-k8s-cluster`) |
| `--workers` | `0` | Number of Kind worker nodes |
| `--kind-node-image` | upstream pinned image | Kind node image, e.g. `myreg.example.com/kindest/node:v1.35.1@sha256:…` (only used with `--setup-k8s-cluster`) |
| `--operator-chart-version` | `2.0.0-beta.10` | Operator Helm chart version (a leading `v` is accepted) |
| `--operator-install-timeout` | `0s` | Helm timeout in seconds, minutes, or hours, such as `30s`, `5m`, or `1h`. `0` uses Helm's default. |
| `--operator-image-pull-policy` | `IfNotPresent` | Operator image pull policy: `Always`, `IfNotPresent`, or `Never` (case-insensitive). |
| `--operator-version` | — | Operator image version (defaults to chart value) |
| `--operator-namespace` | `wandb-operators` | Namespace for the operator |
| `--install-cert-manager` | `auto` | Cert-manager install mode: `auto`, `true`, `false` |
| `--install-nginx-gateway` | `auto` | Nginx-gateway-fabric install mode: `auto` (reuse an existing install, never upgrade it), `true` (install, or upgrade an existing release to the pinned version together with its CRDs and the Gateway API CRDs), `false`. See [Upgrade nginx-gateway-fabric](../operations/managing.md#upgrade-nginx-gateway-fabric). |
| `--install-kube-state-metrics` | `false` | kube-state-metrics install mode, applied **only when `--observability-mode=full`**: `false` (default — wsm won't install or remove KSM, and `kube_*` metrics aren't collected), `auto` (detect an existing KSM anywhere in the cluster and reuse it, otherwise install one), `true` (force install). When wsm manages KSM (`auto`/`true`) it installs into its own `kube-state-metrics` namespace and also enables the operator chart's KSM scrape (`telemetry.scrape.kubeStateMetrics`, off by default in the chart) so the `kube_*` metrics are actually collected. `false` is fully hands-off: if a prior `auto`/`true` run installed KSM, switching back to `false` leaves it in place — remove it with `destroy --include-kube-state-metrics` or `cluster cleanup`. Automatic teardown of a wsm-installed KSM only happens when a later run drops the observability mode below `full` (the scrape is also turned back off then). A customer's own KSM is never touched. |
| `--enable-gateway-api` | `true` | Enable Gateway API support in cert-manager |
| `--include-cr` | `false` | Also deploy the WeightsAndBiases CR in this run. Left off, this command installs only the operator stack (phase 1) and you run `wsm deploy-v2 wandb deploy` separately (phase 2). When set, all `wsm deploy-v2 wandb deploy` CR flags apply here too. |
| `--mirror-registry` | — | Pull every chart and image from this registry (e.g. `harbor.corp:5443`), and set the per-subchart Helm image values so the managed-service operators pull from it. The managed data-plane images (incl. the Kafka/Bufstream broker) keep upstream refs and reach the mirror via each node's container-runtime registry mirror — not this flag. Populate it first with `wsm registry mirror --to <same-host>`. See [On-Prem Deployment](../deployment/on-prem.md). |
| `--insecure-registry` | `false` | Use plain HTTP / skip TLS verification when fetching from `--mirror-registry`. Required for plain-HTTP `registry:2`; **never** in production. |
| `--registry-ca-file` | — | PEM CA bundle to trust for an HTTPS `--mirror-registry` with a self-signed / internal-CA cert. Used for chart pulls and mounted into the operator so its server-manifest fetch trusts the registry. |
| `--gateway-api-crd-url` | — | Fetch the Gateway API CRDs from this URL instead of the GitHub default (use a mirrored copy for air-gapped installs). |
| `--skip-gateway-api-crds` | `false` | Never fetch the Gateway API CRDs; fail if they are missing or older than the version nginx-gateway-fabric requires (v1.7.0). |
| `--allow-unsupported-arch` | `false` | Deploy even if the cluster has non-amd64 nodes. The wandb-operator image is amd64-only and crashes under emulation on arm64 (e.g. Kind on Apple Silicon); WSM fails fast on this by default. |
| `--openshift` | `false` | Enable OpenShift compatibility for the operator and bundled managed-service pods (MySQL/moco, Redis, ClickHouse, SeaweedFS), and disables the telemetry pod-log agent (it needs hostPath and root). The bundled frontend still can't run on OpenShift, so bring your own ingress — see [On-Prem Deployment](../deployment/on-prem.md). |
| `--watchtower-enable-secret-writes` | `false` | Set `WATCHTOWER_ENABLE_SECRET_WRITES` on the operator, granting Watchtower `create/update/patch/delete` on Secrets in the install namespace. **Broad** — that namespace holds the database, object-store, OIDC, license and operator-managed credentials. Off by default; Watchtower can still reference Secrets an admin created out of band. |
| `--watchtower-enable-db-admin` | `false` | Set `WATCHTOWER_ENABLE_DB_ADMIN` on the operator, enabling Watchtower's email-domain migration, which writes directly to the W&B application database. **Irreversible** bulk rewrite of user records; cluster mode only. Off by default. For the same migration from the CLI, without this flag, see [`wsm user migrate-email-domain`](#wsm-user-migrate-email-domain). |
| `--observability-forward-endpoint` | — | OTLP endpoint to forward telemetry to. **Required** when `--observability-mode=forward` |
| `--observability-otel-secret` | — | Name of the OTEL connection secret (`telemetry.otel.secretName`). Chart default `wandb-otel-connection` if unset. Applied when mode is `full` or `forward` |
| `--observability-otel-protocol` | — | OTEL exporter protocol, e.g. `http/protobuf` or `grpc` (`telemetry.otel.protocol`). Chart default if unset |
| `--observability-otel-service-name` | — | OTEL `service.name` resource attribute (`telemetry.otel.serviceName`). Chart default if unset |
| `--observability-otel-resource-attributes` | — | Additional OTEL resource attributes, comma-separated `key=value` (`telemetry.otel.resourceAttributes`). Chart default if unset |
| `--observability-forward-protocol` | — | OTLP forwarding protocol, e.g. `http/protobuf` or `grpc` (`telemetry.forwarding.otlp.protocol`). Only applied when `--observability-mode=forward` |
| `--observability-forward-headers` | — | OTLP forwarding headers as repeatable `key=value` pairs, e.g. `Authorization=Bearer …` (`telemetry.forwarding.otlp.headers`). Only applied when `--observability-mode=forward` |

> Watchtower's Metrics tab reads pod usage from `metrics.k8s.io`, so the cluster needs metrics-server. Kind clusters created by wsm already have it; on your own cluster, install it if `kubectl top pods` fails.

> These `--observability-otel-*` / `--observability-forward-*` flags configure the operator's telemetry Helm release, so they live on `wsm deploy-v2 operator` only. `--observability-mode` is shared (it also toggles per-service telemetry on the CR — see `wsm deploy-v2 wandb deploy`).

> **Phase split:** by default the operator command installs only the operator stack; it does **not** create the W&B CR. Install the operator stack here, then run `wsm deploy-v2 wandb deploy`. Pass `--include-cr` to do both in one run.

#### Examples

```bash
# Install just the operator (+ cert-manager, nginx-gateway) into an existing cluster
wsm deploy-v2 operator --context my-cluster

# Pin an operator chart version; an optional leading v is normalized for OCI
wsm deploy-v2 operator --context my-cluster \
  --operator-chart-version v2.0.0-beta.10

# One shot: create a local Kind cluster, install the operator, and deploy the CR
wsm deploy-v2 operator --context kind-wandb \
  --setup-k8s-cluster --cluster-name wandb --include-cr --size dev

# Air-gapped: pull every chart and image from a mirror registry
# (populate it first with `wsm registry mirror --to harbor.corp:5443`)
wsm deploy-v2 operator --context prod --mirror-registry harbor.corp:5443

# Deploy the operator configured for OpenShift's restricted-v2 SCC
wsm deploy-v2 operator --context ocp --openshift

# Full in-cluster observability, opting in to kube-state-metrics (detect-and-reuse,
# else install) so kube_* dashboards get data — KSM is off by default
wsm deploy-v2 operator --context prod --observability-mode full \
  --install-kube-state-metrics auto

# Force-install kube-state-metrics even if auto-detect would reuse an existing one
wsm deploy-v2 operator --context prod --observability-mode full \
  --install-kube-state-metrics true

# Forward telemetry to an external OTLP endpoint without installing Grafana
wsm deploy-v2 operator --context prod --observability-mode forward \
  --observability-forward-endpoint https://otel.example.com/v1/metrics \
  --observability-forward-protocol http/protobuf \
  --observability-forward-headers Authorization="Bearer ${OTEL_TOKEN}"
```

---

### `wsm deploy-v2 operator openshift-status`

Reports whether the installed operator was deployed with `--openshift`. OpenShift mode isn't reconciled from the CR, so re-running `operator` without `--openshift` silently reverts it — use this to check the current state before an upgrade.

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--operator-namespace` | `wandb-operators` | Namespace where the operator is installed |

#### Examples

```bash
# Check whether OpenShift mode is enabled on the installed operator
wsm deploy-v2 operator openshift-status --context ocp

# Point at a non-default operator namespace
wsm deploy-v2 operator openshift-status --context ocp --operator-namespace wandb-operators
```

---

### `wsm deploy-v2 operator kube-state-metrics-status`

Reports every kube-state-metrics install found in the cluster (across all namespaces, Deployments and StatefulSets) — namespace, image/version, and readiness — and whether `wsm` manages it (via the deployment marker). Works even with no operator installed. More than one instance is flagged, since duplicate KSMs double-count `kube_*` series.

Ownership is determined from the wsm deployment marker: with `--operator-namespace` unset (the default) every namespace is scanned for a marker claiming KSM; pass `--operator-namespace` to scope the check to one operator's namespace.

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--operator-namespace` | — | Operator namespace to check for the wsm ownership marker; empty scans all namespaces |

#### Examples

```bash
# Any cluster: list every KSM (namespace, version, readiness) and whether wsm owns it
wsm deploy-v2 operator kube-state-metrics-status --context prod

# Scope the ownership check to a specific operator namespace
wsm deploy-v2 operator kube-state-metrics-status --context prod --operator-namespace wandb-operators
```

---

### `wsm deploy-v2 operator destroy`

Uninstalls the `wandb-operator` Helm release. cert-manager, nginx-gateway, and kube-state-metrics are shared infrastructure and are left in place by default; opt into removing them with `--include-cert-manager` / `--include-nginx-gateway` / `--include-kube-state-metrics`. To remove everything `wsm` deployed (operator, cert-manager, nginx-gateway, kube-state-metrics, **and** any W&B CRs) in one shot, use [`wsm cluster cleanup`](#wsm-cluster-cleanup) instead. This command does not delete the W&B instance; destroy it first with [`wsm deploy-v2 wandb destroy`](#wsm-deploy-v2-wandb-destroy).

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--operator-namespace` | `wandb-operators` | Namespace where the operator is installed |
| `--include-cert-manager` | `false` | Also uninstall the cert-manager Helm release (shared infra — only if nothing else in the cluster relies on it) |
| `--include-nginx-gateway` | `false` | Also uninstall the nginx-gateway-fabric Helm release (shared infra) |
| `--include-kube-state-metrics` | `false` | Also uninstall the kube-state-metrics Helm release (shared infra — only if `wsm` installed it and nothing else in the cluster relies on it; a customer's own KSM is never removed) |

#### Examples

```bash
# Uninstall the operator only, keeping cert-manager and nginx-gateway
wsm deploy-v2 operator destroy --context prod

# Point at a non-default operator namespace
wsm deploy-v2 operator destroy --context prod --operator-namespace wandb-operators

# Also tear down the shared infra wsm installed (operator + cert-manager + nginx-gateway)
wsm deploy-v2 operator destroy --context prod \
  --include-cert-manager --include-nginx-gateway
```

---

### `wsm deploy-v2 wandb deploy`

Deploys a W&B instance (WeightsAndBiases CR).

```bash
wsm deploy-v2 wandb deploy [flags]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--cr-file` | — | Path to a custom WeightsAndBiases CR YAML file. Validated strictly: unknown/misspelled fields error out |
| `--wandb-name` | `wandb` | Name of the W&B instance |
| `--wandb-namespace` | `wandb` | Kubernetes namespace for the CR |
| `--wandb-hostname` | `http://localhost:8080` | External URL for accessing W&B |
| `--wandb-version` | — | Server manifest version (defaults to `0.86.0`; a leading `v` is accepted). Cross-checked against the published [`wandb/local`](https://hub.docker.com/r/wandb/local/tags) tags — see the note below. List valid values with [`wsm deploy-v2 wandb list-versions`](#wsm-deploy-v2-wandb-list-versions) |
| `--mirror-registry` | — | Install the W&B instance from this mirror. Defaults `--manifest-repository` to `oci://<mirror>/wandb/server-manifest` (charts, operator/infra images, and the rewritten app images come from the mirror). The managed data-plane images (ClickHouse/MySQL/Redis/SeaweedFS/Kafka) keep their upstream refs and reach the mirror via each node's container-runtime registry mirror — not `spec.global.imageRegistry`. Populate the mirror first with `wsm registry mirror`. |
| `--manifest-repository` | — | Server manifest source. Accepts an OCI repository (`oci://…`, pulled over HTTPS) **or** a local `file://` path mounted onto the operator pod (the no-TLS option for plain-HTTP / insecure air-gap installs; a plain-HTTP `oci://` mirror is rejected). Auto-set to `oci://<mirror>/wandb/server-manifest` when `--mirror-registry` is provided and this is unset. |
| `--size` | `dev` | Deployment size profile: `dev`, `micro`, `small`, `medium`, `large`, `xlarge`, `xxlarge` |
| `--license` | — | W&B license string |
| `--license-file` | — | Path to a file containing the W&B license |
| `--oidc-client-id` | — | OIDC client ID as `<secret-name>:<key>` (`spec.wandb.oidc.clientId`). Optional; leave unset to disable OIDC. Ignored for any leaf already set via `--cr-file` |
| `--oidc-client-secret` | — | OIDC client secret as `<secret-name>:<key>` (`spec.wandb.oidc.clientSecret`) |
| `--oidc-issuer-url` | — | OIDC issuer URL as `<secret-name>:<key>` (`spec.wandb.oidc.issuerUrl`) |
| `--oidc-auth-method` | — | OIDC auth method as `<secret-name>:<key>` (`spec.wandb.oidc.authMethod`) |
| `--oidc-session-length` | — | OIDC session length, e.g. `720h` (`spec.wandb.oidc.sessionLength`). Optional; `--cr-file` wins if it already set the value |
| `--image-registry` | — | **Deprecated.** Retarget container images to this registry (`spec.global.imageRegistry`). Use `--mirror-registry`, or `--cr-set spec.global.imageRegistry=<host>` for a different data-plane registry. |
| `--custom-ca-cert-file` | — | Path to a PEM CA certificate to trust in W&B workloads; repeatable, each file's contents is appended to `spec.global.customCACerts` |
| `--image-pull-secret` | — | Name of an image pull Secret for private-registry authentication; repeatable |
| `--custom-ca-configmap` | — | Name of a ConfigMap holding CA certificates to trust in W&B workloads (`spec.global.caCertsConfigMap`) |
| `--proxy-http-url` | — | Literal `HTTP_PROXY` URL, no credentials (`spec.global.proxy.httpProxy.value`). Mutually exclusive with `--proxy-http-secret` |
| `--proxy-https-url` | — | Literal `HTTPS_PROXY` URL, no credentials (`spec.global.proxy.httpsProxy.value`). Mutually exclusive with `--proxy-https-secret` |
| `--proxy-http-secret` | — | Secret ref `<name>:<key>` for a credentialed `HTTP_PROXY` URL (`spec.global.proxy.httpProxy.valueFrom`). Use this rather than `--proxy-http-url` when the URL embeds `user:pass@` — the operator rejects credentials in a literal value |
| `--proxy-https-secret` | — | Secret ref `<name>:<key>` for a credentialed `HTTPS_PROXY` URL (`spec.global.proxy.httpsProxy.valueFrom`) |
| `--no-proxy` | — | Extra `NO_PROXY` entry appended to the operator's in-cluster exclusions (`spec.global.proxy.noProxy`); repeatable. Use for external endpoints (e.g. a BYOB object store) that must bypass the proxy |
| `--objectstore-copies` | — | Managed object store replica copies (`spec.objectStore.managedObjectStore.copies`). Operator default applies when unset. Applies to the default managed instance only (see note below) |
| `--object-store-storage-size` | — | Override the managed object store (SeaweedFS) storage size, e.g. `20Gi`. Must be under ~30Gi: the operator derives SeaweedFS `volumeSizeLimitMB` from it and the master rejects a limit ≥ 30000. Unset uses the size preset's default. Applies to the default managed instance only |
| `--bucket-proxy` | — | Route object-store access through the W&B app instead of direct client access (`spec.wandb.bucketProxy`). Operator default applies when unset |
| `--admin-console` | `true` | Enable the admin console (`spec.adminConsoleEnabled`). Disable it with `--admin-console=false` |
| `--security-allow-user-team-creation` | — | Allow users to create teams (`spec.wandb.security.allowUserTeamCreation`) |
| `--security-disable-code-saving` | — | Disable code saving (`spec.wandb.security.disableCodeSaving`) |
| `--security-allow-anonymous-public-projects` | — | Allow anonymous access to public projects (`spec.wandb.security.allowAnonymousPublicProjects`) |
| `--security-disable-sso-provisioning` | — | Disable SSO user provisioning (`spec.wandb.security.disableSSOProvisioning`) |
| `--security-insecure-allow-apikey-admin-access` | — | Allow admin access via API key, insecure (`spec.wandb.security.insecureAllowAPIKeyAdminAccess`) |
| `--security-hide-upgrade-banner` | — | Hide the upgrade banner (`spec.wandb.security.hideUpgradeBanner`) |
| `--artifact-gc` | — | Enable artifact garbage collection (`spec.wandb.retention.artifactGarbageCollection`) |
| `--data-retention-period` | — | Data retention period, e.g. `720h`; units: `h` (hours), `m` (minutes), `s` (seconds) (`spec.wandb.retention.dataRetentionPeriod`) |
| `--email-sink` | — | Email notification sink URL as `<secret-name>:<key>`; mutually exclusive with `--smtp-*` (`spec.wandb.notifications.email.sink`) |
| `--smtp-host` / `--smtp-port` / `--smtp-username` | — | SMTP server settings. Host, port, username, and password must all be present after merging flags with `--cr-file` (`spec.wandb.notifications.email.smtp.*`) |
| `--smtp-password` | — | SMTP password as `<secret-name>:<key>` (`spec.wandb.notifications.email.smtp.password`). May complete SMTP settings supplied by `--cr-file` |
| `--slack-client-id` | — | Slack client ID. Client ID and secret must both be present after merging flags with `--cr-file` (`spec.wandb.notifications.slack.clientId`) |
| `--slack-client-secret` | — | Slack client secret as `<secret-name>:<key>` (`spec.wandb.notifications.slack.clientSecret`). May complete Slack settings supplied by `--cr-file` |
| `--cr-set` | — | Set an arbitrary CR field as `<path>=<value>`, e.g. `spec.wandb.version=0.85.1`; repeatable. Values are YAML-typed (`3`→number, `true`→bool, `[a,b]`→list). Overrides the built-in template, `--cr-file`, and the typed flags above (see note below) |
| `--gateway-class` | `nginx` | Gateway class name (selects Gateway API mode; the default). Mutually exclusive with `--ingress-class` |
| `--ingress-class` | — | Ingress class name (selects Ingress mode). Takes precedence over the default `--gateway-class`; setting both explicitly is an error |
| `--ingress-name` | — | Override the generated Ingress resource name (defaults to the CR name) |
| `--create-ca` | `true` | Create a self-signed CA issuer for TLS |
| `--issuer-name` | — | cert-manager Issuer name for TLS (requires `--create-ca=false`) |
| `--create-aws-ingress-class` | `false` | Create an AWS ALB IngressClass (requires `--ingress-class`) |
| `--create-aws-storage-class` | `false` | Create a default AWS `gp3` StorageClass |
| `--add-ingress-annotations` | `false` | Add AWS load-balancer annotations to the managed Gateway (**Gateway API mode only**; ignored in Ingress mode) |
| `--observability-mode` | unset | Telemetry mode: `off`, `full` (in-cluster Victoria Metrics stack **+ local Grafana**), or `forward` (Victoria stack + forward OTLP externally). On this command it toggles per-service telemetry on the CR (unset keeps the operator default, enabled; `off` disables it); the chart-level `--observability-otel-*` / `--observability-forward-*` knobs live on [`wsm deploy-v2 operator`](#wsm-deploy-v2-operator). |
| `--retention-policy` | `detach` | Behavior on CR deletion: `detach` (leave infrastructure running) or `purge` (delete all managed resources and PVCs) |

> **Default managed instance.** Managed `mysql`, `redis`, `objectStore`, and `clickhouse` are keyed by instance name; `wsm` builds a single instance under the reserved key `default`. Flags that tune managed infra — `--observability-mode` (per-service telemetry) and `--objectstore-copies` — only affect that `default` instance. To run multiple instances or tune a differently-keyed one, supply the full shape via `--cr-file`.
>
> **Setting arbitrary CR fields with `--cr-set`.** Rather than adding a dedicated flag for every CR field, `--cr-set <path>=<value>` sets any field on the CR by its dotted path. It applies last — after the built-in template, `--cr-file`, and the typed flags — so it always wins, and the operator's CRD validates the result on apply. Use it for fields without a dedicated flag; use `--cr-file` for large or deeply-nested shapes. Values are parsed as YAML, so types infer automatically; a numeric-looking value targeting a string field (e.g. `spec.wandb.version=1.0`) is applied as the string. List **indices** are not addressable, and map **keys containing dots** (e.g. annotation keys like `eks.amazonaws.com/role-arn`) can't be targeted because the path splits on every dot — use `--cr-file` for both. Example:
>
> ```bash
> wsm deploy-v2 wandb deploy --context <ctx> \
>   --cr-set spec.objectStore.default.managedObjectStore.SeaweedObjectStoreSpec.filerStorageSize=50Gi \
>   --cr-set spec.wandb.additionalHostnames='[wandb.corp.example.com]'
> ```

> **Observability.** `--observability-mode` is applied to the operator chart during `wsm deploy-v2 operator` (it enables the `victoria-metrics-operator` and, for `full`, the `grafana-operator` dependencies the chart requires, and opts the matching telemetry CRDs — VictoriaMetrics, plus Grafana for `full` — into the operator's crd-installer) and also toggles per-service telemetry on the CR. Enabling telemetry on an existing install is done in two steps — install the telemetry CRDs and wait for them to be established, then turn the stack on — so the operators don't race missing CRDs. `full` deploys Grafana and the Victoria Metrics/Logs/Traces stack as ClusterIP services in the W&B namespace — view Grafana with [`wsm telemetry grafana`](#wsm-telemetry) and VictoriaMetrics with [`wsm telemetry victoria`](#wsm-telemetry). `forward` ships OTLP data to `--observability-forward-endpoint` and does not run Grafana (VMUI is still available via `wsm telemetry victoria`). With `full` or `forward`, a log-agent DaemonSet also collects pod logs (in `forward` they go to the external endpoint too). It runs as root with hostPath mounts and leaves `/var/lib/victoria-log-agent/<namespace>` on each node after uninstall. It's disabled when the mode is `off`, and always disabled with `--openshift`.

#### Examples

```bash
# Minimal deploy against an already-installed operator
wsm deploy-v2 wandb deploy --context prod

# Pin a specific server version; an optional leading v is normalized for both flags
# and --cr-set overrides
wsm deploy-v2 wandb deploy --context prod --wandb-version v0.84.0
wsm deploy-v2 wandb deploy --context prod --cr-set spec.wandb.version=v0.84.0

# TLS with a self-signed CA (https hostname triggers cert-manager wiring)
wsm deploy-v2 wandb deploy --context prod \
  --wandb-hostname https://wandb.example.com --create-ca

# OIDC, each leaf sourced from a Secret as <secret-name>:<key>
wsm deploy-v2 wandb deploy --context prod \
  --wandb-hostname https://wandb.example.com --create-ca \
  --oidc-client-id wandb-oidc:clientId \
  --oidc-client-secret wandb-oidc:clientSecret \
  --oidc-issuer-url wandb-oidc:issuerUrl \
  --oidc-session-length 720h

# Forward proxy: keep credentials in a Secret and append external NO_PROXY hosts
wsm deploy-v2 wandb deploy --context prod \
  --proxy-http-secret wandb-proxy:http-url \
  --proxy-https-secret wandb-proxy:https-url \
  --no-proxy s3.corp.example.com --no-proxy oidc.corp.example.com

# The admin console is enabled by default; explicitly disable it when not wanted
wsm deploy-v2 wandb deploy --context prod --admin-console=false

# Attach private-registry credentials to every W&B workload; repeat as needed
wsm deploy-v2 wandb deploy --context prod \
  --image-pull-secret harbor-pull --image-pull-secret ecr-pull

# Harden an SSO-managed deployment and suppress the in-app upgrade banner
wsm deploy-v2 wandb deploy --context prod \
  --security-disable-sso-provisioning \
  --security-disable-code-saving \
  --security-hide-upgrade-banner

# Enable artifact garbage collection and retain application data for 30 days
wsm deploy-v2 wandb deploy --context prod \
  --artifact-gc --data-retention-period 720h

# Configure an email sink and Slack; sensitive values stay in Kubernetes Secrets
wsm deploy-v2 wandb deploy --context prod \
  --email-sink wandb-notifications:email-sink \
  --slack-client-id wandb-prod \
  --slack-client-secret wandb-notifications:slack-client-secret

# Configure authenticated SMTP instead of an email sink
wsm deploy-v2 wandb deploy --context prod \
  --smtp-host smtp.example.com --smtp-port 587 \
  --smtp-username wandb --smtp-password wandb-notifications:smtp-password

# Air-gapped: pull everything (app + DB images, server manifest) from one mirror
wsm deploy-v2 wandb deploy --context prod --mirror-registry harbor.corp:5443 --wandb-version 0.85.1

# Air-gapped, split registry (replaces the deprecated --image-registry): charts/manifest
# from the mirror, but the managed data-plane images from a different registry.
# The operator prepends spec.global.imageRegistry to the full upstream path, so
# other-reg.corp must preserve full upstream paths (e.g. other-reg.corp:5443/cybozu-go/moco).
# Without --cr-set, spec.global.imageRegistry stays empty and the data-plane images
# reach the mirror only via each node's container-runtime registry mirror (see on-prem.md).
wsm deploy-v2 wandb deploy --context prod --mirror-registry harbor.corp:5443 \
  --cr-set spec.global.imageRegistry=other-reg.corp:5443 --wandb-version 0.85.1

# Set a CR field that has no dedicated flag, via --cr-set (repeatable, YAML-typed)
wsm deploy-v2 wandb deploy --context prod \
  --cr-set spec.wandb.additionalHostnames='[wandb.corp.example.com]' \
  --cr-set spec.objectStore.default.managedObjectStore.SeaweedObjectStoreSpec.filerStorageSize=50Gi

# Advanced shapes: hand the whole CR in a file
wsm deploy-v2 wandb deploy --context prod --cr-file ./my-wandb.yaml
```

---

### `wsm deploy-v2 wandb destroy`

Destroys a W&B instance.

```bash
wsm deploy-v2 wandb destroy [flags]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--wandb-name` | `wandb` | Name of the W&B instance to destroy |
| `--wandb-namespace` | `wandb` | Namespace of the W&B instance |

> This command requires a WSM deployment marker for the CR. It will refuse to delete CRs not managed by WSM.

---

### `wsm deploy-v2 wandb get-ca-cert`

Retrieves the W&B internal CA certificate to a local file.

```bash
wsm deploy-v2 wandb get-ca-cert [flags]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--wandb-name` | `wandb` | Name of the W&B instance |
| `--wandb-namespace` | `wandb` | Namespace of the W&B instance |
| `--output-dir` | `.` | Directory to write the CA certificate file (`<name>.crt`) |

---

### `wsm deploy-v2 wandb list-versions`

Lists the W&B server versions you can deploy — the published [`wandb/local`](https://hub.docker.com/r/wandb/local/tags) tags at or above the minimum supported version, newest first. Non-release build tags and `latest` are excluded. Reads Docker Hub only, so no `--context` is required.

```bash
wsm deploy-v2 wandb list-versions
```

> **Version cross-check.** `wsm deploy-v2 wandb deploy` (and `wsm deploy-v2 operator --include-cr`) reject a resolved version — whether from `--wandb-version`, `--cr-file`, or `--cr-set spec.wandb.version` — that is not one of these published tags, failing fast instead of surfacing later during reconciliation. The check is **skipped** when installing from a mirror (`--mirror-registry` / `--manifest-repository`), since Docker Hub is unreachable in that offline path.

---

## `wsm cluster`

Manages local Kind clusters.

### `wsm cluster create`

Creates a new Kind cluster.

```bash
wsm cluster create [flags]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--cluster-name` | `kind` | Name of the Kind cluster |
| `--workers` | `0` | Number of worker nodes |
| `--http-port` | `8080` | Host port mapped to HTTP ingress |
| `--https-port` | `8443` | Host port mapped to HTTPS ingress |
| `--kind-node-image` | — | Override the Kind node image (e.g. point at a mirrored `kindest/node` for offline cluster bootstrap) |
| `--insecure-registry-host` | — | Configure containerd to pull from this host over plain HTTP (e.g. `host.docker.internal:5000`). Pairs with `wsm registry mirror --plain-http` for local-laptop testing against a plain-HTTP `registry:2`. See [On-Prem Deployment](../deployment/on-prem.md). |

#### Examples

```bash
# Single-node cluster with default ports
wsm cluster create --cluster-name wandb

# Use higher host ports when 8080/8443 are taken (e.g. OrbStack/Docker Desktop proxies)
wsm cluster create --cluster-name wandb --http-port 18080 --https-port 18443
```

---

### `wsm cluster destroy`

Destroys a WSM-managed Kind cluster.

```bash
wsm cluster destroy [flags]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--cluster-name` | `kind` | Name of the Kind cluster to delete |

> Only clusters created by WSM (verified by deployment marker) can be destroyed with this command.

---

### `wsm cluster list`

Lists the local Kind clusters that carry the WSM deployment marker, i.e. the ones `wsm cluster destroy` will accept. It switches to each Kind cluster's context to look for the marker, then restores your current context. No flags.

```bash
wsm cluster list
```

---

### `wsm cluster cleanup`

Deletes **all** WSM-managed resources from a cluster.

```bash
wsm cluster cleanup [flags]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `-y`, `--yes` | `false` | Don't ask for confirmation |

It asks for confirmation first unless `--yes` is passed. This removes:
- W&B CRs and their namespaces
- W&B operator releases
- cert-manager, nginx-gateway-fabric and kube-state-metrics, each only if a WSM deployment marker claims it
- WSM deployment markers

> Resources without WSM markers are not deleted. A shared component wsm didn't install (for example a cert-manager that was already on the cluster) is left in place.

---

## `wsm registry`

Tools for mirroring W&B's install artifacts to a customer-controlled container registry. Pair with `wsm deploy-v2 operator --mirror-registry <host>` for on-prem / air-gapped installs.

See [On-Prem Deployment](../deployment/on-prem.md) for the end-to-end walkthrough.

### `wsm registry mirror`

Pulls every chart and image required by `wsm deploy-v2 operator` from its upstream source and pushes a copy to the customer's mirror.

```bash
wsm registry mirror --to <host> [flags]
```

Scope: the operator OCI chart + its images, and the cert-manager, nginx-gateway-fabric, and kube-state-metrics OCI charts plus the component images each deploys. With `--wandb-version` it also mirrors the W&B server manifest and every image it references — the application images and the managed data-plane server images (ClickHouse/MySQL/Redis/Kafka/object-store) — and rewrites the manifest's image refs to point at your mirror. The managed-service **operator** images (moco/redis/seaweedfs/altinity) and their sidecars come with them. The image sets are derived by rendering the charts and parsing the manifest, so they always match what an install actually pulls.

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--to` | — | **Required.** Hostname of your mirror, e.g. `harbor.example.com` or `localhost:5000`. |
| `--insecure` | `false` | Skip the target mirror's TLS certificate verification while keeping HTTPS. Does not affect upstream downloads. |
| `--plain-http` | `false` | Use HTTP for the target mirror, including chart, image, and server-manifest uploads. Upstream downloads stay on HTTPS. |
| `--dry-run` | `false` | Print the source → target mirroring plan without pushing. |
| `--operator-chart-version` | `2.0.0-beta.10` | Operator chart version; also used as the tag for the operator binary image. Match this to the version you'll pass to `wsm deploy-v2 operator`. |
| `--wandb-version` | — | W&B server version (e.g. `0.84.0`). When set, also mirror the server manifest and every application + managed data-plane image it references, rewriting them to point at the mirror. |
| `--exclude-operators` | — | Comma-separated managed types (`clickhouse`, `mysql`, `redis`, `object-store`) whose **operator** images to skip — for when you run your own cluster-wide operator. The managed data-plane service is still mirrored. |
| `--exclude-managed` | — | Comma-separated managed types to skip **entirely** — operator *and* data-plane images — for when you use an external service. |
| `--skip-managed-images` | `false` | Alias for `--exclude-managed clickhouse,mysql,redis,object-store`. |

The two exclusion flags cover independent cases: `--exclude-operators <type>` mirrors the managed data-plane service but not W&B's operator for it (you bring your own); `--exclude-managed <type>` skips the type completely (you bring an external service). Kafka can't be excluded with either flag: `kafka` is rejected, and its images are always mirrored.

Re-runs are idempotent: before copying, `mirror` compares the upstream manifest digest with the one already at the destination and skips the artifact when they match (reported as `• already mirrored` and counted under `skipped` in the summary). Only missing or changed artifacts are pushed, so a run that failed partway can simply be repeated. If either digest can't be read, the artifact is copied. The rewritten server manifest is always re-pushed, since its refs point at your mirror and it never matches upstream.

Auth is read from your Docker config (`~/.docker/config.json`). Run `docker login <mirror-host>` before this command for any registry that requires credentials.

### `wsm registry check`

Verifies that every artifact `wsm registry mirror` pushes is present in your mirror. It computes the **same destination set** as `mirror` (operator chart + images, cert-manager, nginx-gateway, the managed-service operator/data-plane images, and — with `--wandb-version` — the server manifest plus every application image it references), then does a manifest check for each.

Pass the **same** `--operator-chart-version` / `--wandb-version` / `--exclude-operators` / `--exclude-managed` / `--skip-managed-images` you mirrored with, or `check` and `mirror` won't agree on the expected set. The server manifest and its application images are read back out of the mirror itself — and the charts are rendered from their copies in the mirror — so `check` works from an air-gapped host with access only to the registry.

```bash
wsm registry check --registry <host> --wandb-version <version> [flags]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--registry` | — | **Required.** Hostname of your mirror to check against. |
| `--wandb-version` | — | W&B server version that was mirrored; when set, also check the server manifest and every application image it references. |
| `--operator-chart-version` | `2.0.0-beta.10` | Operator chart version that was mirrored (must match `wsm registry mirror`). |
| `--exclude-operators` | — | Managed types whose operator images to skip checking (match `--exclude-operators` you mirrored with). |
| `--exclude-managed` | — | Managed types to skip checking entirely (match `--exclude-managed` you mirrored with). Kafka cannot be excluded. |
| `--skip-managed-images` | `false` | Alias for `--exclude-managed clickhouse,mysql,redis,object-store` (match the flag you mirrored with). |
| `--insecure` | `false` | Skip TLS certificate verification while keeping HTTPS. Does not enable HTTP or an HTTP fallback. |
| `--plain-http` | `false` | Use HTTP for all requests to the mirror, including server-manifest readback with `--wandb-version`. |
| `--fail-on-missing` | `false` | Exit non-zero if any artifact is missing. |

For an HTTPS mirror with a private certificate, use `--insecure` with both
`registry mirror` and `registry check`. For an HTTP mirror, use `--plain-http`
with both commands. `--insecure` does not enable HTTP or an HTTP fallback.
The mirror command applies these flags only to its destination; it continues
to download published upstream artifacts over verified HTTPS.

```bash
wsm registry mirror --to localhost:5000 --plain-http --wandb-version 0.84.0
wsm registry check --registry localhost:5000 --plain-http --wandb-version 0.84.0 --fail-on-missing
```

### `wsm registry create-repos`

Pre-creates, in **Amazon ECR**, every repository `wsm registry mirror` will push to. ECR — unlike Harbor, Artifactory, GCR, or a local `registry:2` — does not create a repository on first push, so run this once before mirroring. It computes the same destination set as `mirror` and is idempotent: repositories that already exist are skipped.

Pass the **same** `--operator-chart-version` / `--wandb-version` / `--exclude-operators` / `--exclude-managed` / `--skip-managed-images` you will mirror with, or some pushes will target repositories that were never created.

```bash
wsm registry create-repos --to <acct>.dkr.ecr.<region>.amazonaws.com[/<prefix>] [flags]
```

Shells out to the `aws` CLI using your AWS config (env / `~/.aws` / IRSA); the caller needs IAM `ecr:CreateRepository`.

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--to` | — | **Required.** ECR registry host plus optional path prefix. Non-ECR hosts are rejected. |
| `--operator-chart-version` | `2.0.0-beta.10` | Operator chart version (must match `wsm registry mirror`). |
| `--wandb-version` | — | W&B server version; when set, also create the server-manifest repo and every application-image repo the manifest references. |
| `--exclude-operators` | — | Managed types whose operator repos to skip (match `--exclude-operators` you mirror with). |
| `--exclude-managed` | — | Managed types whose operator **and** data-plane repos to skip (match `--exclude-managed` you mirror with). Kafka cannot be excluded. |
| `--skip-managed-images` | `false` | Alias for `--exclude-managed clickhouse,mysql,redis,object-store` (match the flag you mirror with). |
| `--region` | parsed from `--to` | AWS region for `create-repository`; must match the region in the ECR host. |
| `--dry-run` | `false` | Print the repositories that would be created, without creating them. |

### `wsm registry push`

Walks a bundle produced by [`wsm download`](#wsm-download) (legacy v1) and pushes every saved image into your registry, re-tagged with the same translation rule as `wsm registry check` / `wsm registry values`. For a v2 install use [`wsm registry mirror`](#wsm-registry-mirror) instead; it needs no bundle.

```bash
wsm registry push --registry <host> [--bundle ./bundle] [flags]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--registry` | — | **Required.** Your private registry to push into, e.g. `harbor.mycorp.internal` |
| `--bundle` | `./bundle` | Path to the bundle directory produced by `wsm download` |
| `--dry-run` | `false` | Print the source → target translations without pushing |
| `--insecure` | `false` | Skip TLS verification when contacting the registry; use it for plain-HTTP or self-signed registries |

Auth is read from your Docker config (`~/.docker/config.json`). An image whose manifest exceeds the 4 MiB limit of the image library wsm uses is skipped and listed at the end with the `docker push` commands to run by hand. Skipped images still count as failed, so the command exits non-zero whenever any image, oversized or not, wasn't pushed.

### `wsm registry values`

Emits a `values.yaml` fragment that overrides each image reference to use your mirror instead of the upstream source. Used by the legacy v1 install flow; not required for the v2 `--mirror-registry` path.

```bash
wsm registry values --registry <host> [-o overrides.yaml]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--registry` | — | **Required.** Target registry, e.g. `myreg.example.com` |
| `-o`, `--output` | `-` (stdout) | Output path |
| `--keep-cache` | `false` | Don't delete `./bundle/charts` after running; speeds up repeated runs. Defined on the `wsm registry` group, but only `values` uses it |

---

## `wsm set-version`

Upgrades (or, with `--force`, downgrades) a running W&B instance by patching only `spec.wandb.version` on its live CR. Every other field stays as deployed, unlike [`wsm deploy-v2 wandb deploy --wandb-version`](#wsm-deploy-v2-wandb-deploy), which rebuilds the CR from flags.

```bash
wsm set-version --context <kubeconfig-context> --wandb-version <version> [flags]
```

It refuses a namespace without the WSM `wandb-cr` deployment marker, exits early if the instance is already at that version, prints the change (`spec.wandb.version: <old> → <new>`) and asks `Proceed? [y/N]` before applying. There is no flag to skip the prompt.

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--wandb-version` | — | **Required.** Target server manifest version; must be at least `0.80.0` unless `--force` |
| `--wandb-name` | `wandb` | Name of the W&B instance |
| `--wandb-namespace` | `wandb` | Namespace of the W&B instance |
| `--dry-run` | `false` | Show the change without applying it (no prompt) |
| `--force` | `false` | Allow downgrades, versions below the minimum, and versions that don't parse as semver |
| `--wait` | `false` | Wait for the instance to report ready after applying |
| `--timeout` | `30m` | How long `--wait` waits |

#### Examples

```bash
# Preview, then upgrade
wsm set-version --context my-cluster --wandb-version 0.86.0 --dry-run
wsm set-version --context my-cluster --wandb-version 0.86.0

# Roll back to an earlier release
wsm set-version --context my-cluster --wandb-version 0.85.1 --force
```

---

## `wsm license`

Inspect and update the W&B license on an instance. The license lives at `spec.wandb.license` on the CR as a plaintext JWT.

### `wsm license info`

Decodes the license and prints its claims (expiry, max teams / users / view-only users, flags, deployment ID, and the `deploy.wandb.ai` link). Only claims present in the token are shown. Prints `no license set` when the field is empty.

```bash
wsm license info --context <ctx> [--json]
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--wandb-name` | `wandb` | Name of the W&B instance |
| `--wandb-namespace` | `wandb` | Namespace of the W&B instance |
| `--json` | `false` | Print the decoded claims as JSON |

### `wsm license set`

Sets or clears the license on a live instance via a read-modify-write of `spec.wandb.license`. Refuses instances wsm did not deploy unless `--force`. At deploy time you can equivalently pass `--license` / `--license-file`, or the universal `--cr-set spec.wandb.license=<jwt>`.

```bash
wsm license set --context <ctx> (--license <jwt> | --license-file <path> | --clear)
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--wandb-name` | `wandb` | Name of the W&B instance |
| `--wandb-namespace` | `wandb` | Namespace of the W&B instance |
| `--license` | — | W&B license string |
| `--license-file` | — | Path to a file containing the W&B license |
| `--clear` | `false` | Clear the license (set to empty) |
| `--force` | `false` | Modify an install even without a wsm deployment marker |
| `--dry-run` | `false` | Show what would change without applying |

---

## `wsm support-bundle`

Collect Lumen support bundles from a v2 instance. The operator (`2.0.0-beta.9`+) installs a suspended collector CronJob per instance, and support bundles are enabled by default on new installs. wsm only reads that CronJob; each collection is a Job created from it, like `kubectl create job --from=cronjob/<name>-support-bundle-collector`.

All subcommands share these flags:

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | current context | Name of the kubeconfig context; falls back to in-cluster config |
| `--wandb-name` | auto-discover | Name of the W&B instance; only needed when more than one matches |
| `--wandb-namespace` | auto-discover | Namespace of the W&B instance; only needed when more than one matches |

### `wsm support-bundle create`

Starts a collection with the operator's `full` preset and prints the bundle ID, which is the Job name (`support-bundle-<hex>`). Only one collection runs at a time per instance; `create` refuses while one is still running, and if two `create`s race, the newer Job deletes itself. Fails if support bundles are disabled or the operator hasn't reported the template ready.

```bash
wsm support-bundle create [--wait | --retrieve]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--wait` | `false` | Stream the collector's logs, then print Lumen's result: bundle location, size, sha256, and each collector's outcome (`collected`, `partial`, `failed`). Ctrl+C stops following but leaves the collection running |
| `--retrieve` | `false` | Implies `--wait`, then downloads the bundle to the current directory with its SHA256 verified, like `retrieve` with its default `--timeout`. For longer downloads, run `retrieve <id> --timeout` instead |

The collection is an ordinary Job (labelled `weightsandbiases.apps.wandb.com/component=support-bundle`), so its logs are also visible with `kubectl logs job/<id>` and in Watchtower's Jobs tab. Lumen logs one line per step (plan, redaction, upload); per-collector outcomes only appear in the final result.

### `wsm support-bundle cancel`

Stops a running collection by deleting its Job and pod. Only Jobs labelled as this instance's support bundles are accepted. A finished collection is left alone. Bundles already uploaded to the bucket are never deleted; a collection cancelled before its upload step uploads nothing.

```bash
wsm support-bundle cancel <bundle-id>
```

### `wsm support-bundle status`

Shows a collection's status (`Pending`, `Running`, `Succeeded`, `Failed`), its start and finish times, and Lumen's result once it has one. Collection Jobs expire 24h after they finish. After that, `status <id>` checks the bucket and reports the stored bundle's location and size, without collection details. The bucket check runs a management Job from the collector template, so it needs support bundles enabled.

```bash
wsm support-bundle status <bundle-id> [--watch | --json]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--watch`, `-w` | `false` | If the collection is still running, stream its logs and print the result when it finishes, like `create --wait` |
| `--json` | `false` | Print the status as JSON |

### `wsm support-bundle list`

Lists the bundles stored in the instance's bucket, plus collections that haven't uploaded yet (status `collecting`). wsm reads the bucket by running Lumen's `bundle-manager` in a short-lived management Job; see [Support Bundles](../operations/support-bundles.md#how-it-works).

```bash
wsm support-bundle list [--sort-by created|size|id|status] [--order ascending|descending|asc|desc] [--limit N] [--json]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--sort-by` | `created` | `created`, `size`, `id`, or `status` (`collecting` before `uploaded`, newest first within each) |
| `--order` | per key | `ascending`/`asc` or `descending`/`desc`; by default `created` and `size` are descending (newest, largest first), `id` and `status` ascending |
| `--limit` | `0` | Show at most this many rows, after sorting; `0` shows all |
| `--json` | `false` | Print the rows as JSON |

### `wsm support-bundle retrieve`

Downloads a stored bundle by ID, exact `s3://` location, or `latest` (the most recently uploaded). It saves to the archive's own name in the current directory unless `-o` is given, and never overwrites a file. The file appears only once the size matches, and the SHA256 too while the collection Job still exists to report it. An `s3://` location is looked up directly, without listing the bucket, so it carries no bundle ID and its SHA256 isn't verified; retrieve by ID to verify it. On a terminal it shows progress (`2.42 MB / 4.93 MB (49%)`). The archive stays a compressed `.tar.gz`; unpack it with `tar xzf`.

```bash
wsm support-bundle retrieve <bundle-id|s3://location|latest> [-o file] [--timeout 2h]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--output`, `-o` | archive name | Output file |
| `--timeout` | `2h` | How long the download may take (the management Job gets 5 extra minutes for the lookup) |

### `wsm support-bundle delete`

Deletes a stored bundle from the bucket by ID or exact `s3://` location. If the ID's collection is still running, wsm cancels it, waits for its pod to stop, then deletes whatever it uploaded. It asks `[y/N]` once first, and without a terminal it refuses unless `--yes` is passed. If the connection drops mid-delete, wsm exits non-zero with "deletion outcome unknown"; run `list` to check.

```bash
wsm support-bundle delete <bundle-id|s3://location> [-y]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--yes`, `-y` | `false` | Don't ask for confirmation |

### `wsm support-bundle --enabled=true|false`

Sets `spec.supportBundle.enabled` on the CR. `--enabled` alone means `true`. When disabled, the operator waits for a running collection, then removes the collector CronJob, its RBAC, and collection Jobs. Bundles already uploaded to the bucket are kept.

```bash
wsm support-bundle --enabled=false
wsm support-bundle --enabled=true
```

---

## `wsm user`

Administers W&B user accounts on a running v2 instance. Both subcommands reach in-cluster Services: the app's GraphQL API, and for `migrate-email-domain` also the instance's MySQL.

- `user admin` only talks to the app, so it also works from outside the cluster through a port-forward plus `--app-address`.
- `migrate-email-domain` connects directly to the MySQL host published in the CR's status, which is an in-cluster Service address. `--app-address` doesn't cover that connection, so run it from somewhere that can reach the cluster network (for example a pod in the cluster).

Both authenticate as **you**, with the API key of an instance admin. Pass it in `WANDB_API_KEY` rather than `--api-key`: a flag value lands in shell history and process listings.

### Persistent flags (all subcommands)

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | **Required.** Name of the kubeconfig context to use |
| `--wandb-name` | `wandb` | Name of the W&B instance |
| `--wandb-namespace` | `wandb` | Namespace of the W&B instance |

Both subcommands also take:

| Flag | Default | Description |
|------|---------|-------------|
| `--app-address` | `$WANDB_APP_ADDRESS`, else `api:8080` | The W&B app's GraphQL endpoint: `host:port` for an in-cluster Service, or `https://host` for anything outside the cluster network |
| `--api-key` | `$WANDB_API_KEY` | API key of an instance admin |

### `wsm user admin`

Grants or revokes instance-admin for one user, through the app's own `updateUser` mutation. Prints whether anything changed.

```bash
wsm user admin <email-or-username> --grant|--revoke --context <kubeconfig-context>
```

| Flag | Default | Description |
|------|---------|-------------|
| `--grant` | `false` | Make the user an instance admin |
| `--revoke` | `false` | Remove the user's instance-admin status |

Pass exactly one of `--grant` or `--revoke`.

### `wsm user migrate-email-domain`

Rewrites every account's email address from one domain to another, for example after a company rename. It writes directly to the instance's MySQL (connection read from the CR's `status.mysqlStatus`), but first checks that your API key belongs to an instance admin, so the change always has an accountable W&B account behind it.

```bash
wsm user migrate-email-domain --from old-corp.com --to new-corp.com --context <kubeconfig-context> [--confirm]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--from` | — | **Required.** Domain to migrate away from, e.g. `old-corp.com` |
| `--to` | — | **Required.** Domain to migrate to, e.g. `new-corp.com` |
| `--confirm` | `false` | Perform the rewrite instead of a dry run |

Without `--confirm` it is a dry run: it reports how many accounts and rows match across every table that holds the address, shows a sample, and writes nothing. With `--confirm` it asks once more, then rewrites.

> **Irreversible.** No record of the previous domain survives the rewrite. It is refused if the matching rows changed between the preview and the confirmation. This is the CLI counterpart of Watchtower's email-domain migration, and it doesn't need [`--watchtower-enable-db-admin`](#wsm-deploy-v2-operator).

---

## `wsm telemetry`

View the in-cluster telemetry UIs deployed by the v2 operator. The telemetry stack is deployed when the operator is installed with `--observability-mode=full` (Grafana + Victoria stack) or `forward` (Victoria stack only). The services are ClusterIP-only, so each subcommand port-forwards to a service (natively, via client-go — **no `kubectl` binary required**) and opens it in your browser. It first reads the installed telemetry mode from the operator release and prints it; if telemetry is off (or Grafana is requested under `forward`) it exits with a clear message instead of a failed forward. Grafana opens straight to the W&B overview dashboard as an anonymous Viewer (dashboards can be edited but not saved) — no login.

```bash
wsm telemetry grafana  --context <kubeconfig-context>   # Grafana dashboards (localhost:3000)
wsm telemetry victoria --context <kubeconfig-context>   # VictoriaMetrics VMUI (localhost:8428/vmui/)
wsm telemetry logs     --context <kubeconfig-context>   # VictoriaLogs VMUI (localhost:9428/select/vmui/)
wsm telemetry vmagent  --context <kubeconfig-context>   # VMAgent scrape-status UI (localhost:8429/)
```

### Persistent flags (all subcommands)

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | — | Name of the kubeconfig context to use (defaults to the current context) |
| `--wandb-namespace` | `wandb` | Namespace where the telemetry stack is deployed |
| `--operator-namespace` | `wandb-operators` | Namespace of the operator Helm release (read to report the installed telemetry mode) |

### Subcommands

| Subcommand | Default service | Port | Path | Mode |
|------------|-----------------|------|------|------|
| `grafana` | `grafana-service` | 3000 | | `full` |
| `victoria` | `vmsingle-victoria-instance` | 8428 | `/vmui/` | `full` or `forward` |
| `logs` | `vlsingle-victoria-logs` | 9428 | `/select/vmui/` | `full` or `forward` |
| `vmagent` | `vmagent-victoria-agent` | 8429 | `/` | `full` or `forward` |

Each subcommand takes `--service` (override the resolved Service name), `--local-port` (0 for an OS-assigned port), `--remote-port`, and `--no-browser`. Services are looked up by their well-known names (above); if the operator has renamed one, pass `--service` to point at it.

---

## Legacy Commands

### `wsm deploy` (Legacy v1 Operator)

For deploying the legacy v1 operator. The subcommands are:

| Subcommand | Description |
|------------|-------------|
| `operator` | Deploy the legacy W&B operator |
| `chart-cm` | Deploy the Helm chart as a ConfigMap |
| `wandb-cr` | Deploy the WeightsAndBiases Custom Resource (v1) |

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `-n, --namespace` | `wandb` | Namespace to deploy into |
| `-a, --airgapped` | `false` | Air-gapped mode: also runs `chart-cm`, storing the chart in the `wandb-charts` ConfigMap |
| `-b, --bundle` | — | Path to a bundle produced by [`wsm download`](#wsm-download) to deploy from |
| `-c, --chart` | — | Path to a custom W&B Helm chart. Takes precedence over the chart in `--bundle` |
| `-v, --values` | — | Path to a values file |

---

### `wsm console`

Opens the v1 W&B admin console in your default browser.

```bash
wsm console
```

This command port-forwards the `wandb-console` service on `localhost:8082` and opens the login URL. It reads the `wandb-password` Secret from the `default` namespace, shells out to the `kubectl` binary, and uses the current kubeconfig context (there is no `--context` flag). On a v2 install the admin console is Watchtower; use [`wsm telemetry`](#wsm-telemetry) for the telemetry UIs.

---

### `wsm list`

Prints the operator and W&B container images a fresh v1 install would pull. It reads the chart versions from the deployer channel API and the latest operator tag from Docker Hub, renders both charts client-side, and lists every image. The optional `weave-trace` component is included. No cluster is needed.

```bash
wsm list
```

| Flag | Default | Description |
|------|---------|-------------|
| `-p, --platform` | `linux/amd64` | **Deprecated** and hidden from help. Still accepted so existing scripts keep working, but it has no effect: the image list doesn't depend on the platform |

For a v2 install, list what will be mirrored with [`wsm registry mirror --dry-run`](#wsm-registry-mirror) instead.

---

### `wsm download`

Builds a `./bundle/` directory for an offline v1 install: the charts under `charts/`, each image saved as `images/<image>/image.tgz`, and the resolved `spec.yaml`. An existing `./bundle` is deleted first. Requires `docker` on your `PATH` (images are fetched with `docker pull` and `docker save`). Push the bundle into your registry with [`wsm registry push`](#wsm-registry-push), and deploy from it with `wsm deploy --bundle`.

```bash
wsm download [-p linux/amd64]
```

| Flag | Default | Description |
|------|---------|-------------|
| `-p, --platform` | `linux/amd64` | Platform of the images to pull |

---

## Utility Commands

### `wsm version`

Print the `wsm` version, git commit, and build date, then exit. Needs no cluster or `--context`.

```bash
wsm version
# wsm v2.0.0 (commit 738c0b9, built 2026-07-17T21:23:14Z)
```

The values are stamped in at build time (GoReleaser on tagged releases; `make build` stamps a `dev` build locally). The version is also available as `wsm --version`.

---

### `wsm preflight`

Runs the operator's preflight checks client-side against a v2 `WeightsAndBiases` CR file, before you apply it. Which checks run comes from the operator's preflight registry (`github.com/wandb/operator/pkg/preflight`): each
registered CR field present in the file triggers its check, so new upstream checks arrive with a dependency bump.

Each check has a **type** and the **access** it needs:

| Type | What it touches |
  |------|-----------------|
| `static` | Configuration semantics from the CR and caller-provided chart values. A static check can resolve a Secret-backed configuration value unless `--offline` is set. |
| `cluster` | The Kubernetes API of `--context` |
| `connection` | An external service the CR points to (database, cache, bucket) |

Access is one or more of `readOnly`, `readWrite` and `resourceCreate`. The checks are loaded from the operator dependency, so updating that dependency automatically makes newly registered checks available to WSM.

  ```bash
  wsm preflight <cr-file> [--context <kubeconfig-context>] [--wandb-namespace <ns>] [--offline] [--verbose]
  ```

| Flag | Default | Description |
  |------|---------|-------------|
| `--context` | current context | Kubeconfig context used to read Secret-backed values (`valueFrom.secretKeyRef`) |
| `--wandb-namespace` | the CR's `metadata.namespace` | Namespace the CR will be deployed to; overrides `metadata.namespace` and is where referenced Secrets are read |
| `--offline` | `false` | Do not contact Kubernetes or read Secrets. Cluster checks are reported `SKIPPED`; static and connection checks using literal values still run from the local machine. |
| `--operator-chart-version` | `2.0.0-beta.10` | Operator chart version checked by `releaseCompatibilityCheck`; a leading `v` is accepted. |
| `--operator-version` | chart version | Operator image version checked against the chart and server manifest. When supplied without `--operator-chart-version`, it selects the matching chart version too. |
| `--operator-chart-repository` | CR mirror or public W&B | OCI repository containing the operator chart. |
| `--operator-chart-plain-http` | `false` | Use plain HTTP for the operator chart lookup only, for a local mirror populated with `wsm registry mirror --plain-http`. The server-manifest registry keeps HTTPS. |
| `--operator-namespace` | `wandb-operators` | Namespace of the installed `wandb-operator` Helm release. `helmApplyModeCheck` compares its stored apply method with how wsm upgrades it. |
| `--acknowledge-legacy-takeover` | `false` | Acknowledge that an existing `apps.wandb.com/v1` CR is converted and taken over immediately when the v2 operator is installed. Without it, `legacyCRTakeoverCheck` fails when a v1 CR is found. |
| `--moco-enabled` | `true` | Effective `moco.enabled` Helm value used by `optionalComponentConsistencyCheck`. |
| `--redis-operator-enabled` | `true` | Effective `redis-operator.enabled` Helm value used by `optionalComponentConsistencyCheck`. |
| `--seaweedfs-operator-enabled` | `true` | Effective `seaweedfs-operator.enabled` Helm value used by `optionalComponentConsistencyCheck`. |
| `--verbose` | `false` | Print actionable warnings, notices and failure explanations after the summary. |

#### What happens when you run it

1. **Confirmation.** If any check that will actually run needs `resourceCreate` access, `wsm` lists those checks and asks `Run them?`. It then separately asks before `readWrite` checks write temporary objects to a configured external object store. Declining either prompt reports only that group as `SKIPPED`, counted in the summary, while the remaining checks continue. The external write confirmation is independent of the cluster-resource confirmation because those checks run from the machine executing WSM. Checks skipped by `--offline` or by the `skipPreflights` annotation never trigger their corresponding prompt.
2. **Results.** Each result prints as `[OUTCOME] <check>`, where the outcome is `PASS`, `FAIL`, `UNKNOWN` (inconclusive, e.g. a referenced Secret cannot be read) or `SKIPPED`.
3. **Summary.** WSM prints the numbers of passed, skipped and failed checks. `UNKNOWN` is counted as failed because both outcomes make the command exit non-zero. With `--verbose`, actionable warnings, notices, failure explanations and skip reasons appear after the summary, such as workload identity that only W&B pods can verify. Routine success messages and skips you asked for (`--offline`, a declined prompt, `skipPreflights`) remain hidden.

Use `--offline` to exercise local selection and validation checks without reaching Kubernetes. Connection checks using literal endpoints can still contact those endpoints; list them in the `skipPreflights` annotation when a fully local run is required.

The hostname check is production-oriented and intentionally rejects `localhost` and loopback IP addresses. A local Kind configuration can skip only that check with `skipPreflights: hostnameConfigurationCheck` when the remaining checks are still useful.

To skip checks, list their names (comma-separated) in the CR's `skipPreflights` annotation:

  ```yaml
  metadata:
    annotations:
      skipPreflights: externalMysqlCheck
  ```

A CR file written by `wsm convert-v2` can be checked directly. Literal v1 MySQL, Redis, ClickHouse and bucket connection values parked in `legacy.operator.wandb.com/*-pending` annotations are filled into the CR that preflight checks, as `convert-v2` does; the file is unchanged.

> **Note:** checks run from the machine running `wsm`, not from inside the cluster. An endpoint reachable only from the cluster network (`*.svc`, a private VPC) can `FAIL` here even though W&B pods can reach it. The operator runs
the same checks in-cluster during reconcile and reports them in the CR's `status.preflights`.

An example CR is at `hack/preflight-example.yaml`.
### `wsm convert-v2`

Diffs the live v1 CR against the v2 CR the conversion webhook would produce, then runs [`wsm preflight`](#wsm-preflight)'s checks against the converted v2 CR.

```bash
wsm convert-v2 [--context <kubeconfig-context>] [flags]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--context` | current context | Kubeconfig context to read the v1 CR from |
| `--wandb-name` | `wandb` | Name of the W&B CR to convert |
| `--wandb-namespace` | `default` | Namespace of the W&B CR to convert |
| `-o`, `--output` | — | Output path: the diff file (unified) or the base path for the two files (split) |
| `--strip-roundtrip` | `false` | Drop the legacy v1-chart/v1-values round-trip annotations that bloat the output |
| `--skip-preflight` | `false` | Don't run preflight checks against the converted v2 CR |
| `--operator-chart-version` | `2.0.0-beta.10` | Operator chart version checked by `releaseCompatibilityCheck`; a leading `v` is accepted. |
| `--operator-version` | chart version | Operator image version checked against the chart and server manifest. When supplied alone, it selects the matching chart version too. |
| `--operator-chart-repository` | CR mirror or public W&B | OCI repository containing the operator chart. |
| `--operator-chart-plain-http` | `false` | Use plain HTTP for the operator chart lookup only, for a local mirror populated with `wsm registry mirror --plain-http`. The server-manifest registry keeps HTTPS. |
| `--operator-namespace` | `wandb-operators` | Namespace of the installed `wandb-operator` Helm release. `helmApplyModeCheck` compares its stored apply method with how wsm upgrades it. |
| `--acknowledge-legacy-takeover` | `false` | Acknowledge that an existing `apps.wandb.com/v1` CR is converted and taken over immediately when the v2 operator is installed. Without it, `legacyCRTakeoverCheck` fails when a v1 CR is found. |
| `--moco-enabled` | `true` | Effective `moco.enabled` Helm value used by `optionalComponentConsistencyCheck`. |
| `--redis-operator-enabled` | `true` | Effective `redis-operator.enabled` Helm value used by `optionalComponentConsistencyCheck`. |
| `--seaweedfs-operator-enabled` | `true` | Effective `seaweedfs-operator.enabled` Helm value used by `optionalComponentConsistencyCheck`. |
| `--verbose` | `false` | Print actionable warnings, notices and failure explanations after the preflight summary. |

Like `wsm preflight`, it exits non-zero when a preflight check fails or is unknown; pass `--skip-preflight` to only produce the conversion. Literal v1 MySQL, Redis, ClickHouse and bucket connection values, which the conversion parks in `legacy.operator.wandb.com/*-pending` annotations until the operator moves them into a Secret, are filled into the CR that preflight checks; the written conversion output is unchanged. The release flags select the chart and operator versions checked against the converted CR. Pass the optional-component flags with the effective operator chart values so the converted CR is checked against the deployment configuration. Use `--verbose` to display actionable compatibility and consistency details.

## Flag Precedence

When multiple configuration sources specify the same CR value (`wsm deploy-v2 wandb deploy`, or `wsm deploy-v2 operator --include-cr`), the resolution order is:

1. `--cr-set <path>=<value>` (highest priority; applied last, so it always wins)
2. Typed command-line flags
3. Custom CR file (`--cr-file`)
4. WSM built-in defaults (lowest priority)

Exceptions where `--cr-file` beats a typed flag:

- The OIDC leaves (`--oidc-client-id`, `--oidc-client-secret`, `--oidc-issuer-url`, `--oidc-auth-method`): a flag is ignored for any leaf the CR file already sets.
- `--oidc-session-length`: ignored, with a notice, when the CR file already sets `spec.wandb.oidc.sessionLength`.

`--cr-set` still overrides both.

---

## Exit Codes

| Code | Meaning |
|------|---------|
| `0` | Success. Dry runs and declined confirmation prompts also exit `0`, except `wsm user migrate-email-domain`, which exits `1` when you decline |
| `1` | Any error (deployment failure, missing prerequisites, failed or inconclusive check); the error message says which |
