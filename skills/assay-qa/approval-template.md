# Approval summary

Present these sections in this order. Ask for approval at the end.

## 1. Discrepancies: ticket vs code

The table from the discrepancy finder. The plan follows the code.

## 2. What will run

Target: `<environment>` (never a production-looking name).

| Flow id | Covers (ticket criterion) | Surfaces | Steps in one line | Writes? |
| --- | --- | --- | --- | --- |

Flow files are in `<project dir>/flows/`; `assay check` is clean. The user can read and edit them before approving.

## 3. Test data

Per flow: the values it uses, with source and confidence. PII masked; masked columns listed.

**Blocked cases** (no flow written): each with the data it needs.
**Sources not reached**: each with why.

## 4. Risky operations (everything that writes)

| Flow | Operation | Target | Cleanup (`ctx.defer`) |
| --- | --- | --- | --- |

**Writes with no cleanup**, if any, listed separately. Each needs an explicit "yes, leave it".

## 5. Before it can run: actions for the user

- Secrets to export as environment variables (names only): ...
- Tunnels, logins or port-forwards to start: ...
- Data to supply for blocked cases: ...

## 6. Ask

"Approve to run against `<environment>`?" Approval covers each no-cleanup write named above.
