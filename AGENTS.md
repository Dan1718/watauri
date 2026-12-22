# Working with Daniel

- Use rebase and merge only for pull requests. Rebase branches onto the latest target branch when updating them. Avoid merge commits and squash merges.
- Open pull requests against `Dan1718/watauri` `main` (the `upstream` remote when working from a fork).
- Whenever a PR includes visual/UI changes, include a before-and-after comparison table in the PR description showing the visual changes (see `.github/pull_request_template.md`).
- For issue work, use a separate branch unless Daniel explicitly asks otherwise.
- Before implementing an issue, explain the context, current problem, and proposed approach, then wait for Daniel's approval. Do not start implementation before approval.
- Ask Daniel to make design choices whenever a task may involve them. In particular, leave higher-level design decisions to Daniel rather than deciding or implementing them unilaterally. If a design question arises during implementation, pause and ask before proceeding with the affected choice.
- Keep backend tasks focused on the backend and update the relevant backend documentation as work is completed.
- After making code changes, run the relevant tests before finishing and report the commands and results.
- Run WaTauri with `bun run dev:app` from `whatsapp-tauri`. The dev sidecar shares `~/.local/share/watauri-dev` across worktrees. Quit the running app from the tray before launching another worktree's sidecar. Use `WATAURI_DEV_BACKEND=external bun run dev:app` to open a desktop frontend against an already-running backend. See [backend development data](whatsapp-tauri/src-go/backend.md#shared-development-data) for setup and migration.
