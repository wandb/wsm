# Published operator sync verification

## Static checks

Format the changed Go files. Use `GOWORK=off make fmt` when formatting the full checkout will preserve unrelated work. Run module verification, build, tests, vet, and lint using the following commands.

```sh
GOWORK=off go mod verify
GOWORK=off make build
GOWORK=off make test
GOWORK=off CGO_ENABLED=0 go vet -tags=containers_image_openpgp ./...
GOWORK=off CGO_ENABLED=0 golangci-lint run --build-tags=containers_image_openpgp --timeout=5m
```

Report pre-existing lint failures separately. Review the final module diff after static checks.

## Server-side dry run and Kind smoke test

Use both checks when CRD, chart, or runtime behavior changed and matching published artifacts exist. If the audit identifies stale artifacts and the user authorizes staging anyway, run static checks and any meaningful dry run against separately available matching CRDs. Treat that result as schema-only unless the matching admission webhooks are installed. Record the runtime blocker and mark affected findings `UNVERIFIED`.

1. Check the container runtime with `docker info`, following the Codex approval flow if the socket is blocked. Use Kind nodes that match the operator image architecture. The current operator image requires amd64. Choose an unused Kind name and check port availability and use free ports such as `18080` and `18443`.
2. Create the test cluster and install the operator chart from the release that passed the audit. The following commands use an example cluster name. Set `sync_chart_version` to the verified chart version. Use an explicit context throughout the smoke test.
   ```sh
   ./wsm cluster create --cluster-name wsm-sync-test --workers 0 --http-port 18080 --https-port 18443
   ./wsm deploy-v2 operator --context kind-wsm-sync-test --operator-chart-version "$sync_chart_version"
   ```
3. Prepare a probe containing the representative v2 CR shape produced by wsm for the affected inputs. Include the changed fields and any omitted or zero-value nested fields under review. Ensure the intended namespace exists. Compare the payload with `ApplyCR` if it performs serialization cleanup. Set `sync_probe_file` to the probe path for the server-side dry run.
   ```sh
   kubectl --context kind-wsm-sync-test apply --server-side --dry-run=server -f "$sync_probe_file"
   ```
4. Deploy the CR via the CLI using representative flags. Poll the readiness field shown below with a bounded timeout.
   ```sh
   ./wsm deploy-v2 wandb deploy --context kind-wsm-sync-test --wandb-hostname http://localhost:18080
   kubectl --context kind-wsm-sync-test -n wandb get weightsandbiases wandb -o jsonpath='{.status.ready}'
   ```
   Use the `--include-cr` install path in a fresh test cluster if the change specifically affects that path.
5. Clean up the cluster created for this run by its exact context and name, even when a smoke test fails.
   ```sh
   ./wsm cluster cleanup --context kind-wsm-sync-test --yes
   ./wsm cluster destroy --cluster-name wsm-sync-test
   ```
   Attempt cluster destruction even if resource cleanup fails.

## Diagnose a failure

- A schema rejection is evidence of a CRD/type or serialization mismatch. Trace the rejected field through the audit and the apply payload.
- A webhook timeout or refusal calls for checking the webhook configuration name, CA injection, operator readiness, and the `WaitForOperator` result.
- A Helm pre-install hook timeout can come from cold image pulls. Inspect events and hook logs. Retry once when they substantiate that cause.
- A ready controller with an unready CR calls for checking reconciliation conditions and operator logs. Compare missing permissions or resources with the audited chart RBAC and controller image.
