# AGENTS.md

Repository guidance for coding agents working on wsm.

## What this is

`wsm` (Weights & Biases Server Manager) is a Cobra-based CLI that installs and upgrades W&B Server on Kubernetes. The repo currently carries **two parallel command surfaces** that share `cmd/wsm/root.go` but otherwise barely overlap:

- **v1 (`wsm deploy`, `wsm list`, `wsm download`, `wsm console`)** — legacy airgapped-friendly flow built around the deployer channel API and an untyped `WeightsAndBiases` CR (`apps.wandb.com/v1`). Helm v3, hand-rolled CR struct in `pkg/crd/weightsandbiases.go`.
- **v2 (`wsm deploy-v2`, `wsm cluster`)** — the actively maintained surface. Imports the operator's typed Go API (`github.com/wandb/operator/api/v2`) and constructs `v2.WeightsAndBiases` directly. Helm v4 + OCI charts, installs cert-manager and nginx-gateway-fabric itself, can create Kind clusters in-process via `sigs.k8s.io/kind`.

New work belongs on v2 unless explicitly maintaining airgapped v1 users. Standalone commands register with Cobra from their own files in `cmd/wsm`.

Unit tests (`*_test.go`) exist in `cmd/wsm` and several `pkg/` packages; run them with `make test` (same build tags as `make build`). CI runs them in the `Test` job alongside build, lint, fmt, `go mod tidy`, and `go mod verify`.

User-facing docs live under `docs/` (getting-started, deployment per cloud, configuration, operations, reference) and are the canonical source for flag semantics and CR field meanings.

## Common commands

```bash
make build          # builds ./wsm from ./cmd/wsm
make test           # runs the unit tests with the build's Go tags
make fmt            # gofmt; CI fails if `git diff --exit-code` is dirty after
make lint           # installs golangci-lint v2.15.0 then runs `go vet` + golangci-lint
make lint-fix       # golangci-lint --fix
make safe-update-deps  # go get -u ./... && go mod tidy
```

Go **1.27.4** is required (matches `go.mod` and CI). On macOS the Makefile sets `CGO_LDFLAGS=-Wl,-w` to suppress linker warnings from the `containers/image` dependency.

`make build` and `make test` use `CGO_ENABLED=0` and the `containers_image_openpgp` tag. Use `GOWORK=off` to verify against the pinned dependencies when a local workspace is active. Registry transport tests open loopback listeners. The untagged `make lint` path uses gpgme, which CI installs.

Two Helm SDKs are imported simultaneously by design:
- `helm.sh/helm/v3` — used only by the legacy `pkg/helm` package serving v1 commands.
- `helm.sh/helm/v4` — used by `pkg/operator` for everything v2 (OCI registry support, `WaitStrategy = "hookOnly"`, etc.).
Don't try to consolidate them without a migration plan.

## v2 CLI surface (the active one)

Cluster-facing `deploy-v2` commands require `--context <kubeconfig-context>` and set it with `kubectl.SetContext` in `PersistentPreRunE`. `wandb list-versions` overrides that hook because it reads Docker Hub.

- `wsm deploy-v2 operator` — installs cert-manager (OCI: `oci://quay.io/jetstack/charts/cert-manager`), nginx-gateway-fabric (OCI: `oci://ghcr.io/nginx/charts/nginx-gateway-fabric`), the wandb-operator (OCI: `oci://us-docker.pkg.dev/wandb-production/public/wandb/charts/operator`), and shared infrastructure including kube-state-metrics when enabled. Use `--setup-k8s-cluster` to create a Kind cluster and `--include-cr` to apply a W&B CR in the same invocation. Helm v4 actions use `WaitStrategy = "hookOnly"` with separate readiness checks.
- `wsm deploy-v2 wandb deploy` — builds and applies the typed W&B instance CR after the operator is installed.
- `wsm deploy-v2 wandb destroy` — deletes the CR.
- `wsm deploy-v2 wandb get-ca-cert` — reads `<wandbName>-root-cert` secret and writes `ca.crt`/`tls.crt` data to a local file.
- `wsm cluster create|destroy|list|cleanup` — Kind cluster lifecycle. `list` and `cleanup` rely on `kubectl.HasDeploymentMarker` (a ConfigMap-based marker written into namespaces by `wsm` so it knows what it owns).

### Other v2 entry points

- `wsm registry mirror|check|create-repos` shares `buildMirrorPlan` and `buildManagedImagePlan` in `cmd/wsm/registry_mirror.go`. Mirror copies the install artifacts. Check renders from the mirror, and ECR repo creation computes the destinations in advance. Keep their destination sets aligned when the artifact set changes. The deploy flags resolve mirrored charts and the W&B manifest. Managed data-plane images rely on each node's container-runtime mirror. [On-prem deployment](docs/deployment/on-prem.md)
- `wsm set-version` and `wsm license set` update an existing instance. Trace them through their own command entry points before changing upgrade or license behavior.
- `wsm telemetry` port-forwards to services selected by the installed observability mode. `wsm support-bundle` runs collection and storage operations with jobs derived from the operator's collector template. [Support bundles](docs/operations/support-bundles.md)
- `wsm preflight` is currently hidden by `pkg/preflight.Available`. The implementation and its tests have build guards until the pinned operator exposes its preflight package.

### How v2 builds the CR

`operator.DefaultWandbCR()` builds the template from the operator's `github.com/wandb/operator/api/v2` types. For a CR flag, start with `addWandbCRFlags`, `wandbCRFlagsFrom`, and `processWandbCR` in `cmd/wsm/deploy_v2.go`. Both `wandb deploy` and `operator --include-cr` use that path. Group new flags with `setFlagGroup` so grouped help shows them in the right place.

The deployment precedence is `--cr-set` → explicit flags → `--cr-file` → defaults. Preserve YAML values when their corresponding flags are omitted. `pkg/operator.ApplyCR` converts the typed CR to an unstructured object, clears operator-owned status and known incompatible empty fields, then applies `--cr-set` overrides before server-side apply with field manager `wsm`. Verify both compilation against the Go API and acceptance by the matching deployed CRD when updating the operator dependency.

### Hand-bumped per release

Constants in `cmd/wsm/deploy_v2.go` need updating each W&B/operator release. The two W&B server-version knobs sit together in one commented `const` block near the top of the file (search `W&B server version policy`):
- `defaultWandbVersion` (currently `"0.86.0"`) — used when `--wandb-version` is unset.
- `minWandbVersion` (currently `"0.80.0"`) — the oldest server wsm will deploy; a resolved version below it (via `--wandb-version`, `--cr-file`, or `--cr-set spec.wandb.version`) is rejected up front by `validateWandbVersion`. Raise it when dropping support for old servers.
- `defaultOperatorChartVersion` (currently `"2.0.0-beta.10"`) is shared by the operator deploy and registry commands. The Go module pin and OCI chart can change independently. Verify that the chart, CRDs, and controller image match the target API before updating the default.

cert-manager (`v1.20.3`), nginx-gateway-fabric (`2.9.0`) and the Gateway API release it requires (`GatewayAPIVersion`, `v1.7.0`) are pinned as constants in `pkg/operator/operator.go`. Bump `GatewayAPIVersion` with `NginxGatewayVersion` from the COMPATIBILITY section of the nginx-gateway-fabric release notes; the Gateway API CRD URL is derived from it. Also update `gatewayAPIStandardCRDs` to the CRD names in that release's `standard-install.yaml`; wsm rejects a bundle that is missing any of them.

## v1 CLI surface (legacy, still present)

- `wsm list` — prints the operator + W&B images that a fresh install would pull. Uses a Bubble Tea spinner UI.
- `wsm download` — builds a `./bundle/` directory containing `charts/`, `images/<image>/image.tgz`, and `spec.yaml` for offline transfer. Requires `docker` on PATH (image save uses `docker pull`/`docker save`).
- `wsm deploy [operator|chart-cm|wandb-cr]` — three-phase v1 install (operator chart → `wandb-charts` ConfigMap for airgapped → `apps.wandb.com/v1` CR). `chart-cm` only runs when `--airgapped`.
- `wsm console` — `kubectl port-forward service/wandb-console 8082:8082` and opens a browser with the auto-login URL built from the `wandb-password` secret.

v1 architecture is unchanged from before the v2 work — the orchestration triangle is still: **deployer channel API** (`https://deploy.wandb.ai/api/v1/operator/channel`, overridable via `DEPLOYER_CHANNEL_URL`) → **`charts.wandb.ai` Helm repo** for the `operator` and `operator-wandb` charts → **`WeightsAndBiases` CR** that the in-cluster operator reconciles. Chart constants in `pkg/helm/consts.go`; CR shape in `pkg/crd/weightsandbiases.go` (`Kind=WeightsAndBiases`, `Group=apps.wandb.com`, `GroupVersion=v1`, `Namespace=default` hardcoded).

## Package layout (non-obvious bits)

- `cmd/wsm/deploy_v2.go` — v2 deploy and cluster command wiring, the shared CR flag plumbing, and Kind cluster helpers.
- `pkg/operator/operator.go` — Helm v4 installation, cleanup, and readiness helpers. `ApplyCR`, `DeleteCR`, and `ListCRs` target the `apps.wandb.com/v2` GVR. `WaitForOperator` waits for `wandb-operator-mutating-webhook-configuration` to get a non-empty CA bundle injected before considering the operator ready.
- `pkg/kind/kind.go` — wraps `sigs.k8s.io/kind` to create/delete clusters in-process. Used by `wsm cluster` and by `--setup-k8s-cluster` in `deploy-v2 operator`.
- `pkg/kubectl/kubectl.go` — context-aware singleton client. `SetContext` + `ResetClients` are the API for switching kubeconfig context mid-process. Also hosts SSA helpers `ApplyUnstructured`, `ApplyCertificate`, `ApplyIssuer`, `ApplyClusterIssuer`, `ApplyIngressClass`, `ApplyStorageClass`, and the deployment-marker ConfigMap helpers (`CreateDeploymentMarker`, `HasDeploymentMarker`, `FindNamespacesWithMarker`, `DeleteDeploymentMarker`) that track what `wsm` owns.
- `pkg/observability/supportbundle` — backs `wsm support-bundle`. Collection Jobs use the suspended CronJob in `status.supportBundle.cronJob` as a template. The Job name is the bundle ID. `list`, `retrieve`, and `delete` copy the same template into a short-lived Job and exec `bundle-manager` in it. The label `app.kubernetes.io/component=support-bundle-manager` keeps these manager Jobs out of collection results. The management Job keeps the collector's ServiceAccount and bucket credentials. The CLI uses kubeconfig credentials for Kubernetes API calls and streams downloads over exec. `pkg/observability/telemetry` holds the observability chart values and service catalog.
- `pkg/helm` (v1 only) — wraps Helm SDK v3. `GetRuntimeObjects` does a client-only dry-run install to render manifests; `ExtractImages` walks the rendered Deployment/StatefulSet/DaemonSet/Job/CronJob/etc. to enumerate container images. This is what `list`/`download` depend on — only those workload kinds are inspected.
- `pkg/helm/values` (v1 only) — `Values` is `map[string]interface{}` with dot-path `GetValue`/`SetValue`/`Merge`/`Coalesce`/`AddHelmValue` helpers. User-supplied values from `--values` files are merged under `wandb:` (chart values) or `operator:` (operator-chart values).
- `pkg/crd/weightsandbiases.go` (v1 only) — hand-rolled v1 CR struct + dynamic-client SSA with `FieldManager: "wandb-controller-manager"`. v2 does not use this; v2's CR comes from the imported operator types and is applied via `pkg/operator.ApplyCR` with `FieldManager: "wsm"`.
- `pkg/deployer` (v1 only) — calls the channel API. v2 does not use this; chart versions are flags/constants.
- `pkg/images`, `pkg/term/pkgm`, `pkg/term/task`, `pkg/spec` — all v1-only.

## Updating wsm when the operator changes

- **[`audit-operator-diff`](.agents/skills/audit-operator-diff/SKILL.md)** compares the committed operator pin with a published ref or the operator checkout selected by `go.work`. It records findings and the approved fix list in `.agents/audit-report.md`.
- **[`sync-operator`](.agents/skills/sync-operator/SKILL.md)** runs the audit, applies approved fixes, and verifies the result. Use `$sync-operator local` to build against the active workspace or `$sync-operator <ref>` to pin a published version. Published-ref verification can use Kind with a running container runtime.

Use [`ship`](.agents/skills/ship/SKILL.md) for Conventional Commits, PR presentation, and the release label. For legacy installations, use the v1 update playbook below.

### v1 update playbook (legacy)

| Change category | File:line | What to edit |
|---|---|---|
| `image.tag` values key renamed | `cmd/wsm/list.go:99-103`, `cmd/wsm/download.go:65-71` | replace dotted path passed to chart values map |
| Sub-chart toggle renamed (e.g. `weave-trace.install`) | `cmd/wsm/list.go:117-120`, `cmd/wsm/download.go:84-86` | replace the literal map key |
| v1 CR API group/version/kind/plural | `pkg/crd/weightsandbiases.go:16-24` | update constants |
| v1 CR spec field added/renamed | `pkg/spec/spec.go` + `pkg/crd/weightsandbiases.go:26-58` | add field + plumb through `NewWeightsAndBiases` and its caller at `cmd/wsm/deploy.go:135` |
| Chart name / repo URL change | `pkg/helm/consts.go:4-6` | edit constants |
| Controller image moved off Docker Hub | `cmd/wsm/list.go:87, 143-184`, `cmd/wsm/download.go:56` | rewrite `getMostRecentTag` or replace call sites |
| Deployer channel API moved | `pkg/deployer/deployer.go:12` | edit constant (also overridable via `DEPLOYER_CHANNEL_URL`) |
| Chart adds new workload kind that holds images | `pkg/helm/helm.go:118-155` `ExtractImage` | extend the type switch |
| Chart starts shipping a webhook | `pkg/helm/chart.go:47-58, 61-71` | set `client.Wait = true; client.Timeout = 5*time.Minute` |

Verify v1 edits with `./wsm list` (no cluster needed).

## Gotchas

- **`apps.wandb.com/v1` vs `apps.wandb.com/v2`** — these are different CRDs reconciled by different operators. Don't mix v1 and v2 in the same cluster. `pkg/crd` is v1, `pkg/operator.ApplyCR` is v2.
- **v2 webhook readiness is load-bearing.** `pkg/operator/operator.go:WaitForOperator` waits for the mutating webhook's CA bundle to be non-empty before returning. Skipping this wait will race the webhook and surface as `failed calling webhook ... connection refused` on the next `ApplyCR`.
- **Singleton kubectl client requires `ResetClients` after `SetContext`.** Any code switching kubeconfig context mid-process (the only example today is `cluster list`) must call `kubectl.ResetClients()` or it will keep talking to the previous context.
- **`weave-trace.install` is force-enabled in v1's `list.go` and `download.go`** before computing images so the trace component's images are included in bundles, even though it ships disabled by default. Only relevant if maintaining v1; v2 doesn't enumerate images this way.
- **v1 CR is always applied to namespace `default`** (`pkg/crd/weightsandbiases.go:81`); only the operator Helm release respects `--namespace`. v2 puts the CR in `--wandb-namespace` (default `wandb`).
- **`getMostRecentTag` (v1, `cmd/wsm/list.go:143`) parses Docker Hub tags as semver and discards anything that doesn't parse** — non-semver tags (branch builds, `latest`) never become the "latest" operator tag.
- **Helm chart download for v1 `operator` chart passes `""` as version** (`cmd/wsm/download.go:62-71`), so `wsm download` always grabs the latest chart from `charts.wandb.ai`. There is no v1 pinning mechanism.

## docs/ tree

Documentation users see lives under `docs/` and includes deployment guides per cloud (Kind / GKE / EKS / AKS), CR field reference, sizing reference, and SSL/TLS configuration. When changing flag semantics or CR field handling in v2, check `docs/reference/commands.md` and `docs/reference/cr-fields.md` and keep them in sync.
