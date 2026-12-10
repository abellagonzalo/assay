## DSL

Flows are Starlark, one per file under `.assay/flows/`. A flow's id is its path under `flows/` without `.star`, for example `orders/refund_paid`. Starlark lacks f-strings, `with`, `try`, `class`, `import`, decorators and `assert`; `assay check` says what to use instead. `while`, recursion, top-level `if`/`for` and reassigning a global are turned off, and `set` is on. A flow may do at most {{STEPS}} Starlark steps of work; waiting happens only through `poll`.

### Flow shape

```python
"""One sentence on what the flow checks.

Requirement: What the system should do, as the ticket states it

Pre-conditions:
- What must hold before the flow runs

Test data:
- The fixed data the flow uses

Notes: Anything else a reader needs
"""

flow(timeout = "5m", tags = ["smoke"])   # optional, at most once, literals only

def setup(ctx, api):                     # optional
    return struct(customer = "c-1")

def verify(ctx, api, db, data):          # required; data is setup's return value
    ctx.step("Title of the step")
    expect(1, "one").to_equal(1)
```

- The module docstring is required. Its first paragraph is the flow's goal, shown in the report's table and heading. After it come optional sections, in the report before the steps: each a line `Heading:` then inline text, a paragraph or `- ` items. The headings are exactly `Requirement`, `Pre-conditions`, `Test data` and `Notes`; any other `Word:` opening a paragraph is the warning `unknown_doc_section`. The report adds each uid minted and each `ctx.now()` taken in `setup` to Test data, and gives Notes for a skipped flow too.
- `setup(ctx, <surfaces…>)` prepares data. `verify(ctx, <surfaces…>, data)` judges the system; `data` is the reserved name for what `setup` returned (use `struct(...)` for several items) and is absent when `setup` is.
- A phase names the surfaces it uses as parameters, after `ctx`. They must be declared in config. `data` and `secrets` are reserved and cannot be surface names.
- The header `flow(timeout=, tags=)` takes literals. Write it on its own line; `flow = flow(...)` hides it.
- Helpers load with `load("@helpers/<file>.star", "name")`: no `..`, no absolute paths. Public helper functions (no leading `_`) need a docstring. A helper may use surfaces, `ctx.defer` and `ctx.uid`, but not `ctx.step`.
- Resources load with `resource("@resources/<path>")`, a clean path under `.assay/resources/`.

### ctx

`ctx` is the first parameter of `setup` and `verify`. It has exactly nine members.

| Member | What it does |
| --- | --- |
| `ctx.step(title)` | Opens a step in `verify`, closing the previous one. An error in `setup`, in helpers and inside a `poll` callback. Calls made in `verify` before the first step go into an implicit, untitled step, with the warning `implicit_step`. |
| `ctx.log(msg, data=None)` | Records a redacted note in the current step. Never affects the verdict. |
| `ctx.defer(fn, *args, **kwargs)` | Pushes a cleanup onto the flow's stack, LIFO. Callable from `setup`, `verify` and helpers; register each undo right after its create. Not allowed inside a `poll` callback. |
| `ctx.run_id` | The run id, `YYYYMMDD-HHMMSS-xxxx`. |
| `ctx.uid(prefix)` | A unique name, `<prefix>-<run_id>-<flowcode>-<n>`, recorded as a `uid` event and the same when the run is replayed with `--run-id`. A literal prefix must match `[a-z][a-z0-9]{0,11}`. |
| `ctx.random` | Seeded by the run id: `choice(seq)`, `int(lo, hi)` (both included), `string(n, alphabet=)` and `shuffle(seq)` (a new list). The same on replay. |
| `ctx.now()` | The wall-clock time as a `time.Time`, recorded. Use it instead of `time.now`, which does not exist. |
| `ctx.secret("name")` | The value of a secret declared under `secrets:`, as a plain string registered for redaction. The name must be a string literal. A flow whose secret the environment does not set is skipped there. |
| `ctx.redact(value)` | Registers a string or bytes value you obtained at run time for redaction and returns it unchanged. Evidence already written is not rewritten: to keep a token out of the call that returned it, give that call `redact=["jwt"]`. |

### Globals

| Global | What it does |
| --- | --- |
| `expect(actual, label)` | Judges `actual` through a matcher; the required positional `label` names the check in reports. |
| `poll(fn, until=pred, timeout="30s", interval="1s", check=True)` | Calls `fn` until `until` judges what it returned true. See below. |
| `flow(timeout=, tags=)` | The optional header. |
| `resource(path)` | A repo file to send, for example as an upload. |
| `struct(...)` | A record, to return several items from `setup`. |
| `fail(msg)` | Ends the flow with `error`, kind `environment`: "I cannot go on". It is not an expectation; use `expect` for what the system should do. |
| `time` | Starlark's time module (`time.parse_duration`, `time.time`, …) without `time.now`. |

### Matchers

`expect(actual, label)` returns an expectation with five matchers. Each can be negated once with `.not_`, as in `expect(x, "…").not_.to_contain(y)`.

| Matcher | Holds when |
| --- | --- |
| `to_equal(expected)` | `actual == expected`. A failure lists every differing path, in at most 20 lines; the event keeps the full actual value. |
| `to_contain(expected)` | A string holds the substring; a list holds an element; a dict holds every key of `expected` with a matching value, ignoring extra keys. Nested lists match in any order against distinct elements, and nested scalars are compared exactly. A failure shows the first diverging path, such as `$.items[?].status: expected "PAID", got "PENDING"`. |
| `to_match(pattern)` | An unanchored RE2 pattern matches a string; anything else is an author error. |
| `to_be_at_least(n)` | `actual >= n`, for numbers. |
| `to_be_at_most(n)` | `actual <= n`, for numbers. |

Write a negative path as a call with `check=False` plus an ordinary `expect` on the result; there is no `expect_error`.

### Calls

Every primitive of every surface also takes four parameters of its own, which the surface tables do not repeat:

| Parameter | Meaning |
| --- | --- |
| `check` | Default `True`: a protocol failure (a non-zero exit, a database error, a cross-origin redirect) ends the phase. `check=False` returns the result instead, with the failure readable on it. |
| `timeout` | The call's limit: the call's own, else `defaults.timeouts.call` in config, else {{CALL_TIMEOUT}}. |
| `title` | A string naming the call in the report, such as `title="Confirm the order"`: its exhibit takes it as its title, instead of the call's automatic summary. |
| `redact` | Keys (headers, JSON keys, form keys) whose values are masked in this call's evidence and in all evidence the flow records after it, cleanups included, however short the value. Masking by key needs the key: a value you take out from under it, such as `res.json()["pin"]`, is masked only if it is at least 6 bytes long. |

A transport failure (connect, DNS, TLS, tunnel, call timeout) is always an `error` of kind `environment`, whatever `check` says. Nothing retries: not a call, not a flow.

### poll

`poll(fn, until=pred, timeout="30s", interval="1s", check=True)` calls `fn()`, passes what it returned to `pred`, and stops when `pred` gives true. `timeout` and `interval` take a duration string or an int of seconds; the defaults are {{POLL_TIMEOUT}} and {{POLL_INTERVAL}}.

- A poll's `timeout` bounds the whole poll: calls inside `fn` run with at most the poll's remaining time, and an attempt starts only when time is left for it.
- Each attempt is recorded as a `poll_attempt` event with its number, elapsed time, whether `until` matched, the short form of the value or the failure, and the seqs of its calls. Events made during an attempt carry that `attempt` number. There is no `expect.final`, and no synthetic expectation: `until` is a predicate, not an assertion.
- A protocol or transport failure inside `fn` counts as a non-match, whatever `check` is; a Starlark error ends the flow with `error` at once.
- An exhausted poll ends the flow with `fail`, citing its last attempt. With `check=False` it returns `struct(matched, value, attempts)` instead.
- `expect`, `ctx.step` and `ctx.defer` are errors inside `fn` and `until`: make `until` return a bool and assert after `poll` returns.

### defer and cleanups

Cleanups run when the flow ends, whatever its verdict, last registered first. A failing cleanup never changes the verdict, and the rest still run. A cleanup that fails, or does not run, becomes a finding that lists the leftovers. Findings never change a verdict or the exit code. A flow's cleanups share a grace budget of {{GRACE}} once its phases end, whatever ended them: a cleanup cut short is `not_finished`, later ones are `not_run`, and each gives a finding.

### Verdicts

| Verdict | Meaning |
| --- | --- |
| `pass` | `verify` ended with every expectation holding. |
| `fail` | The system misbehaved: the first expectation that did not hold, a protocol failure under `check=True` in `verify`, or an exhausted `poll`. It ends `verify`; later steps show as not reached. |
| `error` | The flow could not be judged. Any failure in `setup` is an `error`. Its kind is `author` (fix the flow: a Starlark error, a misused primitive) or `environment` (a human must look: a transport failure, a timeout, `fail(…)`, an interrupt). |
| `skipped` | The environment does not bind a surface the flow uses, or does not set a secret it reads, or pre-flight failed, or the run was aborted before the flow started. The reason says which. |

A run ends `completed` (every selected flow has a verdict of its own), `aborted` (cut short; the flows it did not reach are skipped) or `preflight_failed` (a problem blocks the run; every flow is skipped with reason `preflight`).

### Timeouts and aborting

- A flow's limit is, in order: its `flow(timeout=)` header, `--flow-timeout` (`RunOptions.FlowTimeout`), `defaults.timeouts.flow` in config, then the default of {{FLOW_TIMEOUT}}.
- `call`, `flow`, `run` and `cleanup` are the timeout scopes. Each gives verdict `error`, kind `environment`, with reason `timeout (scope: <scope>): did not finish within <d>`. An interrupt gives reason `interrupted`.
- `--timeout`, the first SIGINT or a SIGTERM aborts the run. The running flow ends with `error`, its cleanups still run, the remaining flows are `skipped` with reason `run aborted: <reason>`, `run_finished` is `aborted` with a reason, and the exit code is 4. A second SIGINT kills the process at once.
- A timeout also stops a busy Starlark loop, not only the step budget.

### Limits and caps

Past a cap a call gives an `error` with a hint, never a truncated result.

| What | Limit |
| --- | --- |
| Terminal output | {{TERMINAL_CAP}} on each of stdout and stderr |
| HTTP body | {{HTTP_CAP}}, request or response |
| SQL rows | {{SQL_CAP}} per query |
| A call's whole result | {{BACKSTOP}}, summed over its text and bytes, on top of the surface type's own caps |
| Text in one event | {{TEXT_LIMIT}}; longer text and any binary payload is stored under `artifacts/` with its size, sha256 and content type |
| Starlark work in one flow | {{STEPS}} steps |
| Redaction | values under 6 bytes are not value-redacted |
| Exit codes | 0 pass or skipped, 1 fail, 2 error, 3 pre-flight failed, 4 aborted, 64 usage; the most severe wins, in the order 64, 3, 4, 2, 1, 0 |
