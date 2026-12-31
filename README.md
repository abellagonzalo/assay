# assay

Reproducible multi-surface QA flows: a Go engine (library + standalone CLI) that runs Starlark flows across terminal, HTTP and SQL surfaces. Flows are written by an LLM; runs are reproducible: no LLM at run time, and every variable input is recorded.

Status: v1 in progress. Runs on Linux and macOS; Windows isn't supported.

## Install

Needs Go 1.27.4 or later:

```sh
go install github.com/abellagonzalo/assay/cmd/assay@latest
```

## Quick start

From the top of the repo you want to test:

```sh
assay init              # scaffold .assay/: config.yaml, CATALOG.md and a starter flow, flows/hello.star
assay check --env local # check the flows statically against the local environment; touches nothing
assay run               # run them against defaults.environment (local)
```

`assay run` prints one line per flow as it goes (on stderr), then the result:

```
pass    hello (5ms)
pass    hello
run 20261228-175131-ychg completed against local: 1 pass, 0 fail, 0 error, 0 skipped (.assay/runs/20261228-175131-ychg)
```

Each run's directory under `.assay/runs/` holds `events.jsonl` (the evidence), `report.md` and `junit.xml`. `assay report` prints a run's report again, and `assay show e42` prints one cited event.

Bind your own surfaces (terminal, HTTP, SQL) and environments in `.assay/config.yaml`, then add flows under `.assay/flows/`, one Starlark file each. Flows are meant to be written by an LLM: point it at `assay reference` and `.assay/CATALOG.md`, or use the `assay-qa` skill in `skills/`.

## Docs

- `assay --help` lists the commands and their flags.
- `assay reference` prints the engine reference: the contract for flow authors, the DSL, and each surface type. Its sources are in [`reference/`](reference/).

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

## License

MIT. See [LICENSE](LICENSE).
