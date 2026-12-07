# ⛔ pre-flight failed · ⏭️ 2 skipped

no environment · 0ms · 2026-12-04 16:41:50Z · run 20261204-164150-80z7 · assay (devel)

Payloads are trimmed here; the full data is in `events.jsonl`.

## Pre-flight problems

Pre-flight failed, so no flow ran.

- <a id="e2"></a>❌ error: no environment is selected at `.assay/config.yaml` — `no_environment` ([e2](#e2))
  - hint: pass --env, set ASSAY_ENV or set defaults.environment; environments are ci, local
- <a id="e3"></a>❌ error: flow x has no module docstring at `.assay/flows/x.star:1:1` — `missing_docstring` ([e3](#e3))
  - hint: start the file with a """…""" string that describes what the flow checks
- <a id="e4"></a>⚠️ warning: secret \<pin> is under 6 characters at `.assay/config.yaml` — `short_secret` ([e4](#e4))
  - hint: value redaction skips it

## Skipped

All 2 flows skipped: pre-flight failed

