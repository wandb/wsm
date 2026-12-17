# Full preflight baseline

This fixture creates an isolated Kind cluster and the external services needed by the selected v2 configuration. It does not install the W&B operator or apply the candidate CR: preflight is intentionally run before installation.

The candidate selects external MySQL, Redis, ClickHouse, and S3-compatible object storage; managed Kafka; a managed Gateway; cert-manager ClusterIssuer TLS; and existing W&B/Kafka service accounts. Checks for mutually exclusive alternatives are expected to be skipped.

## Setup

```bash
./hack/preflight-all-suite/setup.sh
```

## Build WSM

```bash
CGO_ENABLED=0 go build -tags containers_image_openpgp -o /tmp/wsm-preflight-all ./cmd/wsm
```

## Run

```bash
printf 'y\ny\n' | /tmp/wsm-preflight-all preflight ./hack/preflight-all-suite/preflight-cr.yaml --context kind-wsm-preflight-all --operator-chart-version 2.0.0-beta.10 --operator-namespace wandb-operators --moco-enabled=false --redis-operator-enabled=false --seaweedfs-operator-enabled=false --altinity-clickhouse-operator-enabled=false --verbose
```

The successful baseline is zero failed and zero unknown. Skips are expected for variants not selected by this CR.

## Teardown

The default teardown deletes only the dedicated Kind cluster. The service containers predated this fixture and remain available to other local tests.

```bash
./hack/preflight-all-suite/teardown.sh
```

To remove the four shared service containers too, run:

```bash
REMOVE_SHARED_SERVICES=true ./hack/preflight-all-suite/teardown.sh
```

## Installer permissions

`installerPermissionsCheck` is reported `SKIPPED` because `pkg/preflight.ExecuteChecks` does not yet receive the installer authorization inputs. The suite does not require it to `PASS`. The cluster uses the Kind admin identity, so its SelfSubjectAccessReviews will pass once those inputs are wired.
