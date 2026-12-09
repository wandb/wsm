# Operator audit procedure

## Inventory and coverage

Start with `git diff --name-status` and `git diff --stat` between the resolved commits. For local mode, diff the baseline commit directly against the working tree and add relevant untracked files to the inventory. Count a rename once and record both paths. Check that the sum of the coverage ledger equals the inventory count.

Assign each path to one bucket. Classify tests first, then v2 Go API, CRD schema, operator chart structure, operator chart templates and profiles, RBAC, telemetry subchart, other deployment files, and internal changes. Record docs, tooling, tests, and v1 API changes as informational when they have no wsm impact. Group internals by concrete behavior, with representative paths and file counts. Link any controller dependency or vendored CRD swap to the corresponding chart and RBAC findings.

Inspect every changed file in the coupled buckets and account for each change with a finding or verified-safe evidence. Check direct couplings even when their operator paths did not change. Locate the current symbols instead of using line numbers from an earlier audit.

## Coupling checks

- **Go API and serialization.** Cross-reference `api/v2` with the CR template and `processWandbCR` in `cmd/wsm/deploy_v2.go`, and with `ApplyCR` in `pkg/operator/operator.go`. Capture changes in field names, types, pointer semantics, JSON tags, and defaults. Walk every `SecretKeySelector`-bearing struct in the target API and any other managed config wsm builds by value with a required nested JSON field. Record each path as a by-value serialization risk, nil-safe behind an omitted pointer, or output-only. A zero-value struct wrapper tagged `omitempty` can still emit a required nested field such as `"key": ""`. Identify existing apply-time workarounds and flag those the new type and deployed schema make removable.
- **CRD schema.** Inspect `config/crd/bases` for changes to required fields, type and property paths, effective defaults, enums, and validation rules including CEL. Compare the before and after schemas with the values wsm actually emits. Record whether changes reject, relax, or alter the default behavior of a normal wsm CR.
- **Chart and RBAC.** Inspect changed chart dependencies, locks, values, value schemas, profiles, templates, and RBAC. Verify wsm's `DeployOperator` values, the webhook configuration name that `WaitForOperator` checks, hook and CRD installation behavior under Helm's `hookOnly` wait strategy, and the RBAC API groups, resources, and verbs the controller needs. Compare the chart's `wandb.version` default with wsm's `defaultWandbVersion`. Record the chart version and the controller image repository and tag separately.
- **Telemetry.** Inspect `deploy/telemetry` values, schema, templates, and dashboards and the `telemetry` block of the operator chart. Account for added, removed, and renamed values with types and defaults. Verify the chart's accepted `telemetry.mode` values against wsm's flags and rendered values, and record changes to scrape targets, selectors, namespaces, and dashboards.
- **Full CR parity.** Recursively walk the target `WeightsAndBiasesSpec` tree. Map every leaf to its existing wsm flag or template, a capability added by the target diff, or a pre-existing gap accessible through `--cr-file`. Only newly added functionality belongs in the new-capability fix list.

## Published OCI freshness

When a chart dependency, image, CRD, or RBAC change affects installation, compare the published chart and controller artifacts with the target ref before completing the deep audit. Identify the OCI URL and version wsm would install from `pkg/operator/operator.go` and `cmd/wsm/deploy_v2.go`. If the target expects a different matching version, inspect it too and identify any required update to the wsm chart pin.

Use `helm show chart <oci-url> --version <version>` for metadata and dependencies and `helm show values` or `helm pull` into a temporary directory when the image, rendered permissions, or packaged CRDs require inspection. Record the digest when available. Compare chart dependencies, effective controller image, relevant CRDs, and RBAC with the source at the target ref. A changed role with the same chart version or a changed controller with the same image tag is a drift signal. Confirm the mismatch in published artifacts when possible.

Use the Codex permission flow for a blocked registry or Git read. Record an unavailable or inconclusive probe as unverified. If the artifacts are required for wsm to work and are stale or unavailable, use `WAIT-FOR-UPSTREAM` and describe what must be published. An override can approve staging explicitly selected fixes. Record blocked checks and mark affected fixes `UNVERIFIED`.

## Report format

Include the date, baseline pin and SHA, mode, target ref and SHA or local checkout and working-tree state, diff size, and OCI probe or local artifact status. Use the following report sections.

- **Summary** gives the recommendation and the impact on wsm.
- **Change coverage ledger** lists buckets, counts, and findings or dispositions. Reconcile the total against the inventory.
- **Verified-safe couplings** cites source evidence for checked contracts and safe serialization paths.
- **Full-surface capability ledger** lists each CR leaf, exposure status, and wsm site or `--cr-file` note.
- **Pre-flight conditions** uses IDs `P1`, `P2`, etc. Include severity, published-artifact evidence, and how to unblock verification.
- **Breaks** uses IDs `B1`, `B2`, etc. Include before and after, operator and wsm sites, resolution options with a recommended default, and how to verify.
- **Mismatches** uses IDs `M1`, `M2`, etc. Include the changed expectation and smallest fix.
- **New capabilities** uses IDs `C1`, `C2`, etc. Include the new field or key, the user-facing behavior, and the edit if approved.
- **Internal-only** uses IDs `I1`, `I2`, etc. Include a concrete change and a representative path per group.
- **Decisions** records approved IDs with resolution options, `none`, or `abort`. Record any explicit staging override and its scope here.
- **Recommended action** records the verdict defined in the skill entrypoint.
