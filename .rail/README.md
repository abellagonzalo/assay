# rail on assay: the issue-worker

[rail](https://github.com/abellagonzalo/rail) works the repo's issues
unattended. Everything it needs lives here:

- `issue-worker.yaml`: the pipeline, copied from rail's
  `pipelines/issue-worker.yaml` (rail@2c26a8c) and pointed at assay.
- `scripts/`: its helpers, copied unchanged from rail's `scripts/rail/`.

A run picks up to 10 open issues labelled `ready-for-agent`, oldest first. For
each one it checks the issue is still ready, then implements it in a worktree
under `.rail/worktrees/` on branch `rail/issue-<n>`. It opens a PR
(`Closes #<n>`) with auto-merge (squash) turned on, and files at most one
follow-up issue as `needs-triage`. An issue that isn't ready is relabelled
`needs-info`, and one that fails is relabelled `needs-triage`, each with a
comment. At the end, the run deletes local branches whose PRs have merged,
appends one summary line to `.rail/notifications.log` and fast-forwards local
`main`. rail's `scripts/rail/README.md` covers each step in detail.

## Running it

From the repo root (not from `.rail/`), with `rail`, `claude`, `gh`
(authenticated, with push access), `git`, `jq` and `curl` on `PATH`:

```sh
rail validate .rail/issue-worker.yaml
rail run .rail/issue-worker.yaml --input label=rail-smoke-test   # no issue has this label: an empty, harmless run
rail run .rail/issue-worker.yaml
rail status <run_id>
```

The agents run with `--permission-mode=bypassPermissions`, so run this only
where unattended edits, pushes and GitHub writes are acceptable. In a
disposable container as root, use `IS_SANDBOX=1 rail run …`.

Run state (`runs/`, `worktrees/`, `queue.json`, `results.log`,
`notifications.log`) is written here too and ignored by `.rail/.gitignore`.

## Keeping it in step with rail

The helpers are generic; only the pipeline was adapted:

- `./scripts/rail/` became `./.rail/scripts/`.
- The `repo` default is `abellagonzalo/assay`, and `worktree_root` is `.rail/worktrees`.
- The check stage reads the v1 spec from issue #19, since assay has no `docs/spec/`.
- The implement stage spells out the "fix docs and review findings in the same PR" rules, since assay's
  `CLAUDE.md` has no "Working an issue" section.

To pick up changes from rail, copy the files again and reapply these edits.
