# Orchestration config

Read by the /orca-conductor skill.

## Settings

- language: Japanese
- base_branch: main
- orca_repo: id:b75b3feb-5a0b-4ea7-add7-1a634e70c390
- worker_agent: claude
- worker_model: claude-opus-5-5
- worker_method: /gemma-code-implement
- max_parallel: 4
- auto_merge: yes
- merge_method: merge
- has_ci: yes
- required_checks: CI/lint, CI/test (ubuntu-latest), CI/test (macos-latest), CI/test (windows-latest)
- no_auto_merge_paths: .github/**, .goreleaser.*, goreleaser.*, .config/**, .claude/**, go.mod, go.sum, go.work, go.work.sum, **/AGENTS.md, CLAUDE.md, **/CLAUDE.md, CLAUDE.local.md, **/CLAUDE.local.md, .mcp.json
- tickets: github-issues
- ticket_scope:
- ticket_assignee: me
- state_in_progress: in progress
- state_done: closed
- state_accepted: not planned
- worktree_stop:
- worktree_stop_dir:

`language` is for reports to the user and the coordinator only. Everything written to the repository or to GitHub
(code, comments, commits, PRs, issues and their comments, by workers or the coordinator) is in English (see the first
note for workers). `.claude/**` also covers agent settings added there later; `goreleaser.*` and `.config/**` cover
the other names GoReleaser reads its configuration from; `**/AGENTS.md` covers nested ones only, as the root
`AGENTS.md` is left open by an accepted policy below.

The user deletes remote branches by hand: the coordinator runs `cleanup-worktree.sh` with `--keep-remote-branch`.

## Repository summary

sail-worktree: a Go CLI (standard library only) that lets several git worktrees of a Laravel Sail project run side
by side. Commands run in the worktree root; no services or containers are needed for the checks.

## Machine checks

- Go code or tests: `gofmt -l .` (must print nothing), `go vet ./...`, `GOOS=windows go vet ./...`, `go test ./...`
- Documents only: the same checks (they are fast), and `README.md` and `README_JA.md` state the same facts.

(As in `AGENTS.md` "Build and test"; change both together.)

## Constraints

## Accepted policies

- 2026-12-04: `AGENTS.md` is not in `no_auto_merge_paths`, by the user's choice, although it holds the design rules and
  the review criteria: most code changes update it, so protecting it would stop auto-merge for them. A change to its
  "Design rules that are easy to break" section is reviewed at tier three (`.claude/review-scope.md`), and the
  coordinator reads every diff. Reopen if a PR weakens a rule without a reason, or if `main` gets branch protection.

## Notes for workers

- Commit messages, PR titles and bodies, issue comments, code and comments are in English (as `AGENTS.md` "Language
  policy" requires for the repository); only reports to the coordinator are in Japanese. This overrides the language
  line of the common rules.
- Read `AGENTS.md` first: its "Design rules that are easy to break" are the project's design documents.
- Tests must pass on Windows too (see "Build and test" in `AGENTS.md`).
- Remote branches are deleted by the user by hand; do not delete them.
