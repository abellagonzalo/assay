# QA report: run 20261204-164150-80z7

no environment · 0ms · 2026-12-04 16:41:50Z · run 20261204-164150-80z7 · assay (devel)

> [!WARNING]
> - ⛔ pre-flight failed, so no flow ran
> - ❌ error: no environment is selected at `.assay/config.yaml` — `no_environment` · event #2
>   - hint: pass --env, set ASSAY_ENV or set defaults.environment; environments are ci, local
> - ❌ error: flow x has no module docstring at `.assay/flows/x.star:1:1` — `missing_docstring` · event #3
>   - hint: start the file with a """…""" string that describes what the flow checks
> - ⚠️ warning: secret \<pin> is under 6 characters at `.assay/config.yaml` — `short_secret` · event #4
>   - hint: value redaction skips it

| # | Flow | Goal | Verdict |
|---|---|---|---|
| [F1](#f1) | x | — | ⏭️ skipped |
| [F2](#f2) | y/z | — | ⏭️ skipped |

## Contents

- [F1: x](#f1) ⏭️ skipped
- [F2: y/z](#f2) ⏭️ skipped

## <a id="f1"></a>F1: x — ⏭️ skipped

Skipped: pre-flight failed

## <a id="f2"></a>F2: y/z — ⏭️ skipped

Skipped: pre-flight failed

<sub>Exhibits leave out the engine's own arguments; the full evidence is in `events.jsonl`, and `assay show eN` prints event #N.</sub>
