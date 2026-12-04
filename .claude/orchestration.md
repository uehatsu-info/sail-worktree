# Orchestration config

Read by the /orca-conductor skill.

## Settings

- language: 日本語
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
- no_auto_merge_paths: .github/**, .goreleaser.yaml, .claude/**, go.mod, go.sum
- tickets: github-issues
- ticket_scope:
- ticket_assignee: me
- state_in_progress: in progress
- state_done: closed
- state_accepted: not planned
- worktree_stop:
- worktree_stop_dir:

The language setting is for reports to the user and the coordinator. Everything in the repository (code, comments,
commit messages, PR text, issues) stays in English, except `README_JA.md`; see `AGENTS.md`.

`main` has no branch protection, so `no_auto_merge_paths` covers everything that defines CI, the release and agent
behaviour.

## Repository summary

sail-worktree: a Go CLI (standard library only) that lets several git worktrees of a Laravel Sail project run side
by side. Commands run in the worktree root; no services or containers are needed for the checks.

## Machine checks

- Go code or tests: `gofmt -l .` (must print nothing), `go vet ./...`, `GOOS=windows go vet ./...`, `go test ./...`
- Documents only: the same checks (they are fast), and `README.md` and `README_JA.md` state the same facts.

## Constraints

None.

## Accepted policies

None.

## Notes for workers

- Read `AGENTS.md` first: its "Design rules that are easy to break" are the project's design documents.
- Tests must pass on Windows too (see "Build and test" in `AGENTS.md`).
- Remote branches are deleted by the user by hand; do not delete them.
