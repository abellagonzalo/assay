# A flow skips itself from setup under the existing `skipped` verdict

A flow often can't be judged in an environment because that environment lacks the test data it needs, and its setup is where it finds out. Before this decision, setup could only `fail()`. That gave `error`, as though the flow or the environment were broken. Now setup (or a helper it calls) calls `skip(reason)`, and the flow ends `skipped`, the same verdict the engine gives a flow it never starts. We redefined `skipped` from "it never ran" to "the environment could not run it". Readers and tools see the same thing either way: this environment couldn't exercise the flow. The reason says why, and the flow's evidence shows whether setup had started.

## Considered options

- **A new verdict** (e.g. `inapplicable`): more precise, but every consumer of verdicts would change: exit codes, JUnit, the console and `--json` summaries, rerun selection, and evidence already stored. A reader would gain nothing they need to act on differently.
- **Keep `fail()` in setup**: no change needed, but the run reports an `error` that nobody needs to fix, and the `fail_as_expectation` lint fires on a correct flow.
- **Reuse `skipped`** (chosen).

## Consequences

- A `skipped` flow may have made calls, registered cleanups and left data behind. Its report section shows setup's exhibits and its cleanups like any flow that started, and its cleanups run and give findings and leftovers as usual.
- Only setup can skip. A `skip` while verify runs is an author `error`, so a broken system can never be turned into a green run by skipping when the expected data doesn't show up. A `skip` inside a cleanup counts as that cleanup failing, and the verdict doesn't change.
- Skipped still exits 0 and is not rerun by `--rerun`, so a run where every flow skips is green. Watch the skipped count.
