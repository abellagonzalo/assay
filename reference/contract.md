## Contract

You write flows; the engine runs them, judges them and records the evidence. You never write evidence or verdicts.

- The rule: never weaken, delete or `.not_`-flip an expectation to get a pass, unless it contradicts the source spec it came from and you say so. A `fail` means the system under test misbehaved; keep it meaning that.
- When you report: cite `e<seq>` plus the run id (for example `e42 of 20260102-030405-ab12`) instead of pasting payloads. `assay show e42` prints one cited event; `assay run --json` gives each failed expectation, its location and its producing call without reading `events.jsonl`.
- An `error` verdict carries a kind. `author` means fix the flow. `environment` means the environment, not the flow or the system, is broken: report it to a human.
- Read `.assay/CATALOG.md` before writing a flow: it lists the surfaces, environments, secret names, helpers and resources this repo offers. Use only what it lists, and run `assay check` after every change.
- Flows hold no URLs, hostnames or secrets: the environment binds surfaces, and `ctx.secret("name")` reads a declared secret.

### Redaction

Redaction is best-effort. The engine masks the values of the secrets it resolved, the values you register with `ctx.redact` or a call's `redact=`, and the sensitive headers, JSON keys and form keys, in everything it records. Secrets you did not register are not redacted: unregistered secrets stay in the evidence. A token a call returns stays in the evidence unless you register it. Values under 6 characters are not value-redacted, because so short a value would match ordinary text; pre-flight warns about a secret that short (`secret_too_short`). Do not rely on redaction to make a secret safe to print.
