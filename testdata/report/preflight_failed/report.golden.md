# assay run 20261204-164150-80z7

- **Environment:** none
- **Outcome:** preflight\_failed
- **Engine:** (devel)
- **Started:** 2026-12-04 16:41:50Z
- **Duration:** 0ms

## Findings

None.

## Pre-flight

Pre-flight failed, so no flow ran.

- <a id="e2"></a>**e2** error `no_environment`: no environment is selected at `.assay/config.yaml`
  - hint: pass --env, set ASSAY\_ENV or set defaults.environment; environments are ci, local
- <a id="e3"></a>**e3** error `missing_docstring`: flow x has no module docstring at `.assay/flows/x.star:1:1`
  - hint: start the file with a """…""" string that describes what the flow checks
- <a id="e4"></a>**e4** warning `short_secret`: secret \<pin\> is under 6 characters at `.assay/config.yaml`
  - hint: value redaction skips it

## Summary

0 pass, 0 fail, 0 error, 2 skipped

| Flow | Verdict | Duration | Reason |
| --- | --- | --- | --- |
| x | ⏭️ skipped |  | preflight |
| y/z | ⏭️ skipped |  | preflight |

