# PROTOTYPE: flow file syntax (throwaway, never merged)

Question: how should a flow file look and read? The same 3 flows are written in 3 candidate syntaxes:

| | `transfer_settles` (HTTP+SQL) | `cli_user_create` (Terminal) | `profile_shows_country` (helper) |
|---|---|---|---|
| **A: module convention** | top-level `surfaces = [...]` + `def run(ctx, api, db)` | flat `ctx.step()` | `load("customers.star")`, `kind="setup"` step |
| **B: one `flow()` call** | `flow(name, surfaces, steps=[step(title, fn)])` | 2 flows in 1 file | `load("//helpers/…")`, `setup=[…]` list |
| **C: header + lifecycle** | bare `flow(surfaces=…)` + `def verify(ctx, s, data)` | flat `ctx.step()` | `load("@helpers/…")`, `def setup()` returns data |

All files parse and resolve with starlark-go (`Set` on, no `while`, no top-level control flow).

## Findings while writing

- **`flow = flow(...)` breaks at runtime.** A global binding shadows the predeclared builtin for the whole file, so the call fails with `global variable flow referenced before assignment`. An LLM will write this. Any design with a header builtin needs a lint/hint for it (or a header that isn't assigned).
- **B forces state through `ctx.state[...]`** because each step is a separate function. That's noisy, and it gives step bodies a different reading order from the step list.
- **Binding surfaces by parameter name (A)** means a typo'd surface is a signature mismatch. `s.api` (C) needs the custom AST pass to catch `s.apii`.
- **A/C flat steps** read like a manual test case. B's step list reads like a table of contents but hides the bodies.
- **Setup split (C)** gives setup failures → `error` and verify failures → `fail` for free, matching the verdict contract.
