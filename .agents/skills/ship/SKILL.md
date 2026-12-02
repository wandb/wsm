---
name: ship
description: Create a feature branch, commit changes, open or update a wsm pull request, or set its release label. Use for explicit shipping, commit, PR, and release-label requests.
---

# Ship wsm changes

Perform the local and GitHub operations the user requests. Use choices the user already supplied. Ask about unresolved choices through the available Codex question tool or a concise conversational question. Follow the active permission policy when a command needs approval.

## Inspect the work

- Read the branch, default branch, tracked and untracked status, and relevant diff. Identify unrelated edits so staging can be scoped to the task.
- For PR work, inspect the specified PR or look up the current branch's open PR. Read its number, head repository and branch, base, title, draft state, and labels. Check authentication or connectivity errors before treating the branch as having no open PR.
- If the user requests a branch and leaves its name open, propose `<GitHub-login>/<short-kebab-description>`. Resolve the login with `gh api user --jq .login` when needed. Use the requested base or the current branch by default. Create a feature branch before committing from the default branch.

## Resolve open-ended shipping requests

For a general request to ship, settle the branch and commit scope and whether to publish. On a feature branch with an existing PR, recommend keeping the branch and offer the relevant action, such as pushing updates, refining the PR, or changing draft state. For a new PR, offer a draft, a ready PR, or local commits only. Ask about the release label when publishing or repairing the release gate and the choice is open. Wait for explicit authorization before pushing or changing a PR. A specific request such as a local commit or a label-only edit already establishes its scope.

## Branch and commit

If commit scope or grouping is unresolved, offer one commit by default or split by subject when the work contains distinct changes. Offer amend or fixup when the user wants to fold changes into an existing commit. Stage explicit paths or hunks and review the staged diff. Keep prior staged work outside the requested commit.

Write Conventional Commit subjects with an uppercase imperative description, no trailing period, and a maximum of 72 characters. Add at most two sentences of body text when they explain a non-obvious reason. Use `git commit --amend` for an authorized tip amendment. For an earlier commit, use a fixup with a non-interactive autosquash only when the user approved rewriting and the working state is safe to rebase. An update to a pushed branch after a rewrite requires explicit authorization for `git push --force-with-lease`. Push only feature branches.

## Open or update a PR

Resolve outstanding PR decisions before pushing. When the user requests a new PR without specifying its state, recommend a draft. For an open PR, push requested commits to its head branch and use its PR number for any requested title, body, or draft-state changes. Keep existing title, body, and labels for a push-only request. Use `main` as the default base for new PRs and honor a different base when explicitly requested. Stop at the requested PR update.

For a new or rewritten PR, derive a title and summary from the branch diff against the PR base. Use any title and summary style the user supplied. If presentation choices remain open, offer the proposed title and a summary style together before writing the PR body. Recommend a short paragraph for a focused change and bullets or a paragraph with bullets for multiple subjects. Read `.github/pull_request_template.md` and `.github/workflows/pr-checks.yml` at runtime. Preserve the template headings and bold Jira line. Fill the Jira key when supplied. Keep the template placeholder otherwise.

- **Title** follows Conventional Commit syntax. Start the description with an uppercase imperative verb, use at least 10 description characters, and keep the full title at 72 characters or fewer with no trailing period.
- **Summary** explains the change and its reason in at least 50 non-whitespace characters excluding the Jira line.
- **Test Plan** records the actual checks and results. The repository uses `make test` for unit tests. Include relevant build, lint, or smoke checks when run. For an operator sync, carry forward upstream blockers and `UNVERIFIED` findings from `.agents/audit-report.md` when that report covers the PR's operator target.
- **Requirements** checkboxes reflect verified results. Report any outstanding unchecked requirements and the corresponding merge gate.

For body changes, save the exact body to a temporary file. Push new commits when requested or required for a new PR. When publishing a new branch to origin for the first time, use `git push -u origin <feature-branch>`. Pass the file to `gh pr create --base <base> --title <title> --body-file <file>` or `gh pr edit <number> --body-file <file>`. Use `--draft` when creating a draft, or `gh pr ready <number>` and `gh pr ready <number> --undo` for authorized state changes on an existing PR.

For a new PR or a requested label change, confirm the release choice if it remains unresolved. Recommend `release:patch` for fixes, `release:minor` for features, `release:major` for breaking changes, or `release:skip` when the merge should cut no release. Reuse an existing valid label on a PR update unless the user chooses a different label. If a label is missing or multiple labels are present on an existing PR and the request includes finishing the PR or repairing its gate, resolve the release choice with the user. Set the chosen label with `gh pr create --label <label>` when creating a PR. For an existing PR, apply the chosen label and remove superseded release labels with `gh pr edit`. After a label change, read the PR back and confirm it has exactly one of the four release labels recognized by the PR checks.

Report the branch, commit subjects, and any PR URL, draft state, release label, or outstanding checks relevant to the request.
