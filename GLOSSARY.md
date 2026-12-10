# assay

A reproducible engine for multi-surface QA flows: an LLM authors a flow, the engine runs it against a chosen environment and produces evidence and a verdict.

## Language

**Flow**:
One executable QA scenario, written in Starlark, that exercises the system under test across one or more surfaces and ends in a verdict. Its required docstring gives its goal and, optionally, its Requirement, Pre-conditions, Test data and Notes, which its report section shows before the steps.
_Avoid_: Test script, test case, scenario file

**Flow header**:
The optional declaration at the top of a flow that sets its own timeout and its tags; a flow has at most one.
_Avoid_: Metadata, decorator, front matter

**Tag**:
A name a flow declares in its header so that flows sharing a concern (e.g. `smoke`) can be selected together.
_Avoid_: Label, category, marker

**Selector**:
How a run names the flows it should run: a flow's id, its path, or a glob over ids. A selection that matches no flow is a usage error, never an empty run.
_Avoid_: Filter, pattern, query

**Surface**:
A named, typed channel through which a flow touches the system (terminal, HTTP, SQL), declared logically by the flow and bound concretely by the environment.
_Avoid_: Driver, adapter, target

**Surface type**:
The kind of a surface (built-in terminal, HTTP or SQL, or one compiled into a custom binary) that defines its binding fields and the primitives it offers, and, through an optional render hook on a primitive, how a call of it shows as an exhibit.
_Avoid_: Driver, plugin, adapter, surface kind

**Flow instance**:
A surface type's state for one flow, such as a consumer that starts with the flow; the engine opens it when the flow starts and closes it after the flow's cleanups, whatever the verdict.
_Avoid_: Session, per-flow connection

**Primitive**:
One operation a surface type offers to flows, such as an HTTP `get` or an SQL `execute`; each call of one is recorded as evidence.
_Avoid_: Method, command, action

**Environment**:
A named profile (e.g. local, staging) that binds logical surface names to concrete endpoints and their credentials; a flow that uses a surface it does not bind, or reads a secret it does not set, is skipped there.
_Avoid_: Profile, stage, target

**Binding**:
How one environment reaches one surface: the concrete endpoint, credentials and connection settings behind a logical surface name.
_Avoid_: Connection, target, endpoint config

**Tunnel**:
A local listener the engine opens in pre-flight, when a binding sets `via`, so that the binding reaches a service it cannot reach directly: a Kubernetes port-forward (`k8s-port-forward`) to an in-cluster service, or a Teleport database tunnel (`teleport-db`) to a database behind Teleport. Its local address takes the place of `{endpoint}` in the binding's endpoint field, and it closes when the run ends. A tunnel that stops other than by being closed is dropped, and is not reopened.
_Avoid_: Port-forward session, proxy, connection

**Secret**:
A named sensitive value, such as a password or token, that the engine resolves at run time from outside the repo and keeps out of all evidence.
_Avoid_: Credential, password, sensitive var

**Sensitive key**:
A header name, or a JSON or form key, whose value is masked wherever it appears in evidence; it comes from the defaults, the project's redaction config, or a call's `redact=`, from that call to the end of its flow.
_Avoid_: Secret key, redacted field

**Registered value**:
A value found at run time, such as a token a call returned, that is redacted wherever it appears in evidence written after it was registered.
_Avoid_: Dynamic secret

**Pre-flight**:
The checks a run makes before any flow starts (configuration, bindings, flow sources, reachability), reporting every problem at once; if it fails, no flow runs.
_Avoid_: Validation, dry run, health check

**Problem**:
One coded, located issue the engine reports so that the author or a human can fix it, whether found before a run or while running a flow.
_Avoid_: Error, diagnostic, lint message

**Project**:
The directory that holds a repo's assay config, flows, helpers, resources, Catalog and runs: `.assay/`, found by walking up from the working directory and committed with the repo, or a private project.
_Avoid_: Workspace, suite

**Private project**:
A project kept in the clone's git directory (`.git/assay/`) instead of the working tree, so that only its owner sees it, git never tracks it and every worktree of the clone shares it. A repo has a project or a private project, never both.
_Avoid_: Local project, personal config

**Helper**:
A reviewed, reusable Starlark function in `.assay/helpers/` that performs setup or teardown outside the system under test (e.g. creating a staging customer).
_Avoid_: Fixture, util, library

**Resource**:
A static, versioned file kept in the repo that a flow sends to the system under test, e.g. as an upload.
_Avoid_: Fixture, asset, attachment, file

**Author**:
Whoever writes a flow — by design an LLM agent, sometimes a human.
_Avoid_: Generator, writer

**Catalog**:
The generated, repo-specific reference an author reads before writing a flow: the surfaces, environments, secrets, helpers and resources available to it.
_Avoid_: Index, manifest, docs

**Run**:
One execution of one or more flows against one environment, producing evidence and verdicts.
_Avoid_: Session, job, execution

**Rerun**:
A new run, with its own identity, of the flows that failed or errored in an earlier run, linked to it; the earlier run's verdicts are never changed.
_Avoid_: Retry, re-execution

**Replay**:
A run made with an earlier run's identity, so that names and random choices come out the same, to reproduce what happened.
_Avoid_: Rerun, retry, repeat

**Phase**:
One of a flow's two top-level functions, `setup` and `verify`, each with its own verdict semantics: a failure in setup gives `error`, a failure in verify gives `fail`.
_Avoid_: Stage, section, step

**Setup**:
The optional first phase of a flow that prepares data outside the system under test, usually through helpers; a flow that breaks here could not be judged, and one that finds the environment cannot run it (e.g. no matching test data) skips itself with a reason. Verify can never skip.
_Avoid_: Fixture, precondition, arrange

**Step**:
A titled stretch of a flow's verification, the unit a report lays out and cites evidence against. Work done before the first titled step lands in one implicit, untitled step.
_Avoid_: Stage, action, phase

**Expectation**:
One named claim a flow makes about a value it observed; the first expectation that does not hold ends the flow with a `fail` verdict.
_Avoid_: Assertion, check

**Producing call**:
The call a failed expectation's value provably came from, cited with the failure; when no call can be shown to have given the flow that value, none is cited rather than a guess.
_Avoid_: Culprit, source call

**Cleanup**:
Work a flow registers to undo what it created, run in reverse order once the flow ends whatever its verdict; a cleanup that fails never changes the verdict.
_Avoid_: Teardown, finally, after-hook

**Grace budget**:
The time a flow's cleanups get, together, once its phases have ended, even after a timeout or an interrupt; a cleanup it cuts short did not finish, and later ones do not run.
_Avoid_: Teardown window, cleanup deadline

**Finding**:
Something a run surfaces for a human to act on that is not a verdict, such as a cleanup that failed and may have left data behind.
_Avoid_: Warning, issue, note

**Leftover**:
Data a flow created in an environment that a failed, unrun or interrupted cleanup, or one whose outcome an incomplete run never recorded, may have left behind.
_Avoid_: Orphan, residue, garbage

**Evidence**:
The engine's own complete record of a run, from which every report is rendered; authors cite it, they never write it.
_Avoid_: Log, trace, output

**Event**:
One entry in a run's evidence, numbered in order so that a report or an author can cite it.
_Avoid_: Record, entry, line

**Artifact**:
A value too large or not textual enough to sit in an event (text over 64 KiB, bytes that are not UTF-8 text, or a list or dict whose JSON takes over 64 KiB), stored whole in its own file under the run directory's `artifacts/` and referenced from the event by relative path, size, sha256 and content type. Text over 64 KiB in any other text field, such as a message, reason or error, is stored the same way, and the event keeps its first 4 KiB and the artifact's path.
_Avoid_: Attachment, blob, dump

**Report**:
A human- or tool-readable rendering of a run's evidence (e.g. Markdown, JUnit) that adds nothing the evidence does not hold.
_Avoid_: Summary, result file

**Exhibit**:
One rendered, citable piece of a flow's evidence in a report, such as a call with its request and response, numbered E1…En within its flow and cited by results and findings.
_Avoid_: Evidence item, entry, record

**Verdict**:
The outcome of one flow in a run: `pass` (every expectation held), `fail` (the system under test misbehaved), `error` (the flow could not be judged) or `skipped` (the environment could not run it: the engine never started it, or its setup found the environment lacked what it needs and skipped it).
_Avoid_: Result, status, outcome

**Timeout scope**:
Which bound ran out when a timeout fires: a call, a flow or the whole run (or a flow's grace budget); every timeout is reported with its scope.
_Avoid_: Deadline, time limit

**Abort**:
A run cut short by its run timeout or an interrupt: the running flow ends with `error`, its cleanups still run, and the flows after it are `skipped`.
_Avoid_: Cancel, kill, crash

**Incomplete run**:
A run whose evidence ends without `run_finished` because its process died (e.g. on SIGKILL) before it could end the run; what was recorded is a valid prefix, and each cleanup with no recorded outcome is reported as "outcome unknown". Unlike an abort, nothing got to run its cleanups.
_Avoid_: Crashed run, killed run, partial run
