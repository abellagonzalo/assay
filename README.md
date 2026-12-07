# assay

Reproducible multi-surface QA flows: a Go engine (library + standalone CLI) that runs Starlark flows across terminal, HTTP and SQL surfaces. Flows are written by an LLM; runs are reproducible: no LLM at run time, and every variable input is recorded.

Status: design. The v1 spec is being charted on the `wayfinder:map` issue.

## Shared or private project

`assay init` scaffolds `.assay/` in the current directory, to commit with the repo so the team shares its flows.

`assay init --private` scaffolds the same project (minus `.gitignore`) in the repo's git directory instead, at `.git/assay/`: only you see it, git never tracks it, every worktree of the clone finds it, and `git clean -fdx` leaves it alone. Nothing in the working tree or its `.gitignore` changes. Deleting the clone deletes it, so back it up if it matters.

A repo has one project or the other, never both. `assay dir` prints the one in use. To move between them, from the repo's top:

```sh
# shared → private
mv .assay "$(git rev-parse --git-common-dir)/assay" && rm "$(git rev-parse --git-common-dir)/assay/.gitignore"
# private → shared
mv "$(git rev-parse --git-common-dir)/assay" .assay && printf 'config.local.yaml\nruns/\n' > .assay/.gitignore
```

Evidence records flow and helper paths relative to the project directory, so runs from before and after a move compare.
