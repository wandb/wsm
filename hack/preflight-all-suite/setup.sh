#!/usr/bin/env bash
set -euo pipefail

CLUSTER_NAME="wsm-preflight-all"
CONTEXT_NAME="kind-${CLUSTER_NAME}"
KIND_NODE_IMAGE="kindest/node:v1.35.1"
CERT_MANAGER_VERSION="v1.21.3"
ENVOY_GATEWAY_VERSION="v1.10.1"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OPERATOR_REPO="${OPERATOR_REPO:-/Users/colander/operator}"
export HELM_CACHE_HOME="${HELM_CACHE_HOME:-${TMPDIR:-/tmp}/wandb-preflight-helm/cache}"
export HELM_CONFIG_HOME="${HELM_CONFIG_HOME:-${TMPDIR:-/tmp}/wandb-preflight-helm/config}"
export HELM_DATA_HOME="${HELM_DATA_HOME:-${TMPDIR:-/tmp}/wandb-preflight-helm/data}"
mkdir -p "$HELM_CACHE_HOME" "$HELM_CONFIG_HOME" "$HELM_DATA_HOME"

start_or_create_container() {
  local name="$1"
  shift
  if docker inspect "$name" >/dev/null 2>&1; then
    if [ "$(docker inspect -f '{{.State.Running}}' "$name")" != "true" ]; then
      docker start "$name" >/dev/null
    fi
    return
  fi
  docker run -d --name "$name" --restart unless-stopped "$@" >/dev/null
}

start_or_create_container wandb-preflight-mysql -p 127.0.0.1:13306:3306 -e MYSQL_DATABASE=wandb_local -e MYSQL_USER=wandb -e MYSQL_PASSWORD=wandb -e MYSQL_ROOT_PASSWORD=wandbroot mysql:8.4 --character-set-server=utf8mb4 --collation-server=utf8mb4_general_ci
start_or_create_container wandb-preflight-redis -p 127.0.0.1:16379:6379 redis:7-alpine
start_or_create_container wandb-preflight-clickhouse -p 127.0.0.1:18123:8123 -p 127.0.0.1:19000:9000 -e CLICKHOUSE_DB=wandb -e CLICKHOUSE_USER=wandb -e CLICKHOUSE_PASSWORD=wandb -e CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1 clickhouse/clickhouse-server:26.2
start_or_create_container wandb-preflight-objectstore -p 127.0.0.1:18333:8333 chrislusf/seaweedfs:4.35 server -s3

if ! kind get clusters | grep -x "$CLUSTER_NAME" >/dev/null; then
  kind create cluster --name "$CLUSTER_NAME" --image "$KIND_NODE_IMAGE" --config "$SCRIPT_DIR/kind.yaml"
fi

kubectl config use-context "$CONTEXT_NAME" >/dev/null
IMAGES=(
  busybox:1.36
  quay.io/jetstack/cert-manager-controller:${CERT_MANAGER_VERSION}
  quay.io/jetstack/cert-manager-cainjector:${CERT_MANAGER_VERSION}
  quay.io/jetstack/cert-manager-webhook:${CERT_MANAGER_VERSION}
  quay.io/jetstack/cert-manager-startupapicheck:${CERT_MANAGER_VERSION}
  quay.io/jetstack/cert-manager-acmesolver:${CERT_MANAGER_VERSION}
  docker.io/envoyproxy/gateway:${ENVOY_GATEWAY_VERSION}
  docker.io/envoyproxy/ratelimit:a7a61514
)
for image in "${IMAGES[@]}"; do
  docker pull "$image" >/dev/null
done
kind load docker-image "${IMAGES[@]}" --name "$CLUSTER_NAME"

helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager --version "$CERT_MANAGER_VERSION" --namespace cert-manager --create-namespace --set crds.enabled=true --wait --timeout 10m
helm upgrade --install envoy-gateway oci://docker.io/envoyproxy/gateway-helm --version "$ENVOY_GATEWAY_VERSION" --namespace envoy-gateway-system --create-namespace --wait --timeout 10m

kubectl --context "$CONTEXT_NAME" apply -f "$OPERATOR_REPO/internal/crdinstaller/crds/operator/apps.wandb.com_weightsandbiases.yaml"
kubectl --context "$CONTEXT_NAME" apply -f "$SCRIPT_DIR/cluster-resources.yaml"
kubectl --context "$CONTEXT_NAME" create secret generic preflight-services --namespace wandb --from-literal=mysql-password=wandb --from-literal=clickhouse-password=wandb --from-literal=s3-secret-key=seaweedfs --dry-run=client -o yaml | kubectl --context "$CONTEXT_NAME" apply -f -
kubectl --context "$CONTEXT_NAME" create secret docker-registry wandb-registry --namespace wandb --docker-server=registry.preflight.test --docker-username=preflight --docker-password=preflight --docker-email=preflight@example.test --dry-run=client -o yaml | kubectl --context "$CONTEXT_NAME" apply -f -
kubectl --context "$CONTEXT_NAME" create configmap wandb-ca --namespace wandb --from-file=preflight-ca.crt="$SCRIPT_DIR/ca.crt" --dry-run=client -o yaml | kubectl --context "$CONTEXT_NAME" apply -f -

kubectl --context "$CONTEXT_NAME" rollout status deployment/cert-manager --namespace cert-manager --timeout=5m
kubectl --context "$CONTEXT_NAME" rollout status deployment/envoy-gateway --namespace envoy-gateway-system --timeout=5m
kubectl --context "$CONTEXT_NAME" wait --for=condition=Ready clusterissuer/preflight-selfsigned --timeout=5m
kubectl --context "$CONTEXT_NAME" wait --for=condition=Accepted gatewayclass/preflight-envoy --timeout=5m

kubectl --context "$CONTEXT_NAME" get nodes
kubectl --context "$CONTEXT_NAME" get storageclass
kubectl --context "$CONTEXT_NAME" get clusterissuer/preflight-selfsigned
kubectl --context "$CONTEXT_NAME" get gatewayclass/preflight-envoy
