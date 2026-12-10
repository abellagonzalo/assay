---
name: assay-qa
description: Plan, write, approve, run and verify black-box assay flows for a PR or feature. Usage - /assay-qa [PR# | feature]
disable-model-invocation: true
---

# assay-qa

Turn a ticket into approved, evidence-backed **flows** run against an **environment**. The code is the source of truth; the ticket is the claim to check.

Vocabulary (flow, surface, environment, helper, secret, verdict) is defined in the assay repo's `GLOSSARY.md`; flows use `assay reference` for syntax. Run `assay reference` and read `<project dir>/CATALOG.md` (`assay catalog`) before writing any flow, and obey the contract it prints.

The **project dir** is what `assay dir` prints: `.assay/` for a shared project, or a private one in the repo's git directory. Run it once and use that path wherever this skill and its briefs say `<project dir>`; never assume `.assay/`.

Each step ends on a **done when**. Do not start the next step before it holds.

## 1. Scope

Resolve the target:
- no argument: the open PR for the checked-out branch (`gh pr view`)
- a number: that PR
- free text: a feature; find its ticket and the code that implements it

**Done when** you can name one PR or feature, its diff or code paths, and one ticket. No PR, or no ticket found: stop and ask the user. Never plan from the diff alone without their say-so.

Find the ticket from the PR's closing references, then a `#n` in the body or branch name; read it per `docs/agents/issue-tracker.md` or `gh issue view <n> --json number,title,body,labels,comments`.

## 2. Discrepancies

Dispatch a subagent with `briefs/discrepancies.md`, passing the ticket text, the PR or feature, and nothing else.

**Done when** it returns a table of ticket-vs-code mismatches, each with the ticket's claim, what the code does (`file:line`) and a severity. Keep it for the approval summary.

## 3. Draft the plan

Write black-box cases that observe behaviour through surfaces only, never internals. Target what the code does; cite the ticket criterion each case covers.

**Done when** every acceptance criterion in the ticket maps to at least one case, or is listed as "not testable black-box" with the reason.

## 4. Environment and secrets

Read `<project dir>/CATALOG.md`. Ask the user which environment to run against; never default one.

- Refuse an environment whose name looks like production. Tell the user to run it by hand.
- List the secret names the cases need. The user exports them as environment variables. Never ask for a value in chat or write one to a file.

**Done when** the user named a non-production environment and confirmed the secrets are exported.

## 5. Test data

Dispatch a subagent with `briefs/test-data.md`, passing the draft cases, the chosen environment and the discrepancy table.

**Done when** every case has its exact data (or is marked **blocked: needs <data>**) and every value carries a source and a confidence. Blocked cases stay in the plan and get no flow until the user supplies the data or drops the case.

## 6. Write the flows

Write one flow per unblocked case under `<project dir>/flows/`, then run `assay check` (it touches no environment). Fix every problem it reports.

- Give each flow's docstring the case's goal as its first line, then its `Requirement:`, `Pre-conditions:` and `Test data:` sections from the plan, and `Notes:` for anything a reviewer needs; the report shows them before the steps.
- Pin stable reference data as a literal with a comment naming its source. Query volatile data in `setup`.
- Anything a flow creates gets `ctx.defer` cleanup right after the create. Prefer flow-created data for anything the flow writes.
- Mask PII in comments and register sensitive values with `ctx.redact`.

**Done when** `assay check` is clean.

## 7. Approve

Present the summary in `approval-template.md`, discrepancies first. A flow that writes (HTTP `POST`/`PUT`/`PATCH`/`DELETE`, SQL `execute`, a state-changing command) is **risky**; list each with its environment and cleanup. Writes with no cleanup form a separate list that needs the user's explicit "yes, leave it".

**Done when** the user approves in words, including each no-cleanup write. Edits to the flows loop back to step 6.

## 8. Run

`assay run --env <env> --json <selectors>`. `assay run` is only for the approved flows.

A `skip` means not covered (a secret or surface was unbound); report it as such. An `error` of kind `environment` goes to the user.

**Done when** the run has a run id and a verdict per flow.

## 9. Verify

Dispatch a subagent with `briefs/verify.md`, passing the run id, the flow paths, the ticket's acceptance criteria and the discrepancy table.

**Done when** it returns a verdict per criterion with evidence cites (`e42 of <run id>`) and each `fail` or `error` classified as system wrong or flow wrong.

For an `error` of kind `author`, fix the flow and `assay run --env <env> --rerun-failed` once. Ask the user before changing a flow a second time. A flow that failed because the system is wrong is never changed.

## 10. Report

Print the verifier's verdicts in chat: criteria covered, criteria not covered (skipped, blocked, untestable), discrepancies, failures with their cites.

Offer a summary comment on the PR or ticket in one line. Show the exact text first, and post it only on the user's yes.
