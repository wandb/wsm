---
name: sync-operator
description: Update wsm v2 for the operator checkout selected by go.work or for a published operator ref. Audit first, apply approved compatibility fixes, and verify with the workspace or the pinned dependency as appropriate.
---

# Sync wsm with the operator

## Choose and audit the target

Use the argument supplied by the user. `local` selects the operator checkout included in the active Go workspace. A branch, tag, SHA, or Go module version selects published-ref mode. When the target is missing, ask which mode to use or offer a changed working-tree pin when resuming an in-progress published sync.

Read and follow [the audit skill](../audit-operator-diff/SKILL.md) with that target. The audit resolves the source, compares it with the committed wsm pin, and writes the decisions and verdict to `.agents/audit-report.md`. Verify the report covers the current baseline and resolved target. When resuming, compare the working-tree pin and diff with the report. Identify fixes already applied and continue with the outstanding approvals. Revisit findings if the operator ref, operator working tree, or publication status changed, and ask again only for decisions affected by those changes.

- `PROCEED` authorizes the recorded fixes. `STOP` and `INFORMATIONAL-ONLY` end the sync.
- `WAIT-FOR-UPSTREAM` blocks the sync unless the user explicitly authorizes staging against that named blocker. If authorized, follow only the recorded choices, run the checks that can give valid results, and mark the affected runtime checks and fixes `UNVERIFIED`.
- Preserve pre-existing edits in both repositories. If the user asks to undo a prior bump, identify the changes introduced by that sync before restoring them.

## Apply the approved changes

### Local workspace

Use the workspace returned by `go env GOWORK` during the audit. For build and test commands, copy its `go.work` and any `go.work.sum` into a temporary directory so Go can record workspace checksums there. Rebase any relative `use` and local `replace` paths against the original workspace directory and make them absolute in the copy. For a vendored workspace, preserve its `vendor` directory alongside the copy. Use `go work edit -json` on the original file to identify the `use` and `replace` entries, then edit only the copy. Point `sync_workspace` at the temporary work file. Leave the original module and workspace files intact and avoid `go get`, `go mod tidy`, and `go work sync`.

Before editing source, run the following baseline build against the local checkout.

```sh
GOWORK="$sync_workspace" CGO_ENABLED=0 go build -tags=containers_image_openpgp ./cmd/wsm ./pkg/operator
```

### Published ref

A published sync normally includes the dependency pin. If a staging override explicitly limits work to source or docs, preserve the module files and report which pin the checks used. When pinning is in scope, set `sync_ref` to the tag, SHA, or Go version resolved in the audit and run the following checks before editing source.

```sh
GOWORK=off go get "github.com/wandb/operator@$sync_ref"
GOWORK=off go mod tidy
GOWORK=off CGO_ENABLED=0 go build -tags=containers_image_openpgp ./cmd/wsm ./pkg/operator
```

Inspect unexpected new direct dependencies or major-version jumps before proceeding. Normal transitive patch/minor updates can accompany the pin.

### Source and docs

Apply the approved findings to the v2 CLI, typed CR construction, and operator integration. Use the baseline build and subsequent compiler errors to locate changed types.

- For a CR flag, follow `addWandbCRFlags`, `wandbCRFlagsFrom`, and `processWandbCR` in `cmd/wsm/deploy_v2.go`. Check both `deploy-v2 wandb deploy` and `deploy-v2 operator --include-cr`, which use the shared CR flags. For a Helm value, trace the input to `DeployOperator` and its release values.
- For an approved `SecretKeySelector` flag, use one `<secret-name>:<key>` flag per leaf and follow the existing parser. Keep `--cr-file` for complex CR shapes. For an approved apply-time workaround, trace the serialized field through `ApplyCR` and record the upstream condition for removing the workaround.

Update `docs/reference/commands.md` for affected flags, defaults, and enums and `docs/reference/cr-fields.md` for affected CR behavior. For a separately requested v1 change, follow the v1 playbook in `AGENTS.md`.

## Verify and finish

Rerun the mode's tagged build after each coherent round of edits. For local mode, use the same workspace for any tests or lint checks and verify that dependency files stayed intact. A runtime result requires matching CRDs and controller artifacts from the local checkout.

For published refs, follow [release verification](references/release-verification.md) for static checks and any required server-side dry run and Kind smoke test. Report the target, approved findings applied, verification results, and blocked checks. Record blockers and `UNVERIFIED` findings in the audit report so a subsequent PR can carry them forward. If local work is intended for release, the published-ref flow pins and verifies the eventual release artifacts.
