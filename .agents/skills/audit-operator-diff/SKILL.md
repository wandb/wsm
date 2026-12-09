---
name: audit-operator-diff
description: Audit how a published wandb/operator ref or the operator checkout selected by go.work affects wsm. Report compatibility breaks, behavior drift, and new capabilities, with an approved fix list for sync-operator.
---

# Audit operator compatibility

Inspect wsm and the operator read-only. Write the audit and user decisions to `.agents/audit-report.md` at the wsm repository root. This report is scratch output for the current audit and the handoff to `$sync-operator`.

## Resolve the target

- Read the baseline module pin from `git show HEAD:go.mod`. Resolve its tag or the commit suffix of its Go pseudo-version.
- For `local`, use the operator checkout selected by the active Go workspace. Confirm `go env GOWORK` points to an existing file, then run the following command to resolve the operator as a workspace module.
  ```sh
  go list -m -f '{{if .Main}}{{.Dir}}{{end}}' github.com/wandb/operator
  ```
  Require a nonempty directory so a module cache entry cannot stand in for a checkout. Verify that its `go.mod` declares `module github.com/wandb/operator`. Compare the pinned commit with the checkout's working tree, including staged and unstaged tracked changes. Inspect untracked operator files on relevant source, schema, or chart paths too. Use working-tree files for target-side checks. If the workspace or baseline is unavailable, report the missing dependency and ask for a suitable workspace or published ref.
- For an explicit ref, resolve the published branch, tag, SHA, or Go version with a suitable existing operator clone (such as `$WANDB_OPERATOR_DIR`) or a temporary upstream clone. Use committed refs for both sides. Use the current remote ref for a published branch. Use a resolved immutable tag or SHA for the handoff.
- With no argument, ask which mode to use unless wsm has an in-progress operator pin change. In that case, offer the changed pin as the published target and keep HEAD's pin as the baseline. Preserve existing edits and record the state of both working trees.

## Audit and decide

1. Follow [the audit procedure](references/audit-procedure.md) for coverage, CR parity, serialization, and chart checks. In published mode, check OCI artifacts early when chart dependencies, CRDs, the operator image, or RBAC change. Surface a confirmed blocker as soon as it is known, then finish the coverage report. For `local`, record that the target is unreleased and assess the checkout's own CRDs, chart, and RBAC.
2. Write the report using [the report format](references/audit-procedure.md#report-format). Record the source, baseline and target identities, evidence, and fixes. Summarize the actionable findings and the report path to the user.
3. Collect any missing decisions together. Use the available Codex question tool or a concise conversational question. State the proposed default for each break before asking.
   - `all` selects every mismatch and new capability and the stated default resolution for each break.
   - `all-mismatches` selects the M findings. Accept combinations such as `all-mismatches, C1`.
   - An ID list such as `B1=A, M1, C1` selects those fixes and option A for B1. Resolve any selected break with an ambiguous resolution before applying it.
   - `none` selects an informational audit. `abort` stops the sync. Staging against a named upstream blocker requires its own explicit approval.

   Expand these choices into approved IDs and selected resolutions under `## Decisions` so sync can apply the recorded scope directly.
4. Record the first applicable verdict under `## Recommended action`.
   - `STOP` when the user aborts.
   - `INFORMATIONAL-ONLY` when the user chooses `none`.
   - `WAIT-FOR-UPSTREAM` when a required published artifact is unavailable or stale. Keep this verdict for staging overrides and record the approval, scope, and affected checks separately under `## Decisions`.
   - `STOP` when a breaking change required for the sync has no approved resolution.
   - `PROCEED` when the sync has an approved path, including a compatible dependency-only published sync the user requested.
   - `INFORMATIONAL-ONLY` when the audit has no approved follow-up.

Return the report path. When invoked by `$sync-operator`, return control after recording the decisions.
