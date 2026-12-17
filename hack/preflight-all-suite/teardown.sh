#!/usr/bin/env bash
set -euo pipefail

kind delete cluster --name wsm-preflight-all

if [ "${REMOVE_SHARED_SERVICES:-false}" = "true" ]; then
  docker rm -f wandb-preflight-mysql wandb-preflight-redis wandb-preflight-clickhouse wandb-preflight-objectstore
fi
