# What does starlark-go actually give us?

Research for [issue #3](https://github.com/abellagonzalo/assay/issues/3). Verified on 2026-11-28 against:

- `go.starlark.net` at commit `4f4267fb140d` (2026-10-21), pseudo-version `v0.0.0-20261021141710-4f4267fb140d`. The module has no semver tags; you pin a pseudo-version.
- `github.com/bazelbuild/buildtools` at commit `f41966ac0376` (2026-11-27); `go get @latest` resolves to `v0.0.0-20260904073137-eaa4d125b423`.
- Go 1.27.4. Throwaway programs in `/tmp` exercised each runtime claim marked **(verified)**.

Source links point at `github.com/google/starlark-go/blob/master/...` (abbreviated `sg:`) and `github.com/bazelbuild/buildtools/blob/main/...` (`bt:`).

## TL;DR

| Claim the design leans on | Verdict |
|---|---|
| Host fully controls `load()` resolution and caching | True. You write the resolver and the cache yourself. |
| `starlarkstruct.Module` / custom `HasAttrs` for surfaces and rich results (`res.json()`) | True. |
| `UnpackArgs` handles kwargs | True, with two catches: it rejects unknown kwargs (good), and a `*float64` target **rejects ints** (`timeout=5` fails). |
| `starlark.Call` a lambda from Go in a polling loop | True. It must run on the same goroutine as the calling thread. |
| `thread.Cancel` + `context.Context` in thread-locals | Partly true. There is no built-in context support. You wire `ctx -> Cancel` yourself, and blocking builtins must watch `ctx` themselves. |
| Go errors surface as `*EvalError` with file/line/backtrace | True. `errors.As` reaches the original Go error. |
| `syntax.Parse` + `resolve.File` catches undefined names | True for names. It does **not** check attributes (`http.gett`) or `load`ed symbol names. |
| `buildtools/warn` usable in-process on `.star` | Partly true. **Its parser rejects `while`**, and an unknown warning name calls **`os.Exit(1)`**. |
| Docstrings for a CATALOG generator | True. `Function.Doc()` at runtime; module docstrings come from the AST only. |
| Language options | `Set`, `While`, `TopLevelControl`, `GlobalReassign`, `Recursion` are all opt-in. **`TopLevelControl` alone is useless without `GlobalReassign`.** |

## 1. `load()` resolution

**Facts**

- `Thread.Load func(thread *Thread, module string) (StringDict, error)` is entirely client-supplied. "Repeated calls with the same module name must return the same module environment or error." (`sg:starlark/eval.go` L41-47)
- The spec leaves the meaning of the module string to the host: "Its interpretation is determined by the application into which the Starlark interpreter is embedded." (`sg:doc/spec.md`, *Load statements*)
- No caching or cycle detection is built in. `sg:starlark/example_test.go` gives two reference implementations to copy:
  - `ExampleThread_Load_sequential`: a map cache. A `nil` entry marks "in progress" and so detects cycles.
  - `ExampleThread_Load_parallel`: a concurrency-safe, duplicate-suppressing cache with a `cycleChecker`.
- Each loaded module runs in a **new Thread** that the loader creates. When module initialisation finishes, all its globals are **frozen** (`sg:doc/spec.md` *Module execution*; `sg:doc/impl.md` *Freezing*). **(verified)** A helper that mutates a module-level list fails with `append: cannot append to frozen list`. Helpers therefore cannot keep mutable module-level state.
- Thread-locals are **not** inherited by the loader's new thread. To give it the run's `ctx`, copy it across yourself (`th.SetLocal("ctx", parent.Local("ctx"))`). Functions loaded from a helper and later *called* by the flow run on the **flow's** thread, so `thread.Local` works inside them.
- Loaded names are bound file-locally by default. `LoadBindsGlobally` is deprecated. Names starting with `_` cannot be loaded (spec).

**Recommendation for `.assay/helpers/`**

Treat the module string as a path relative to `.assay/helpers/`:

1. `filepath.Clean` it, then reject absolute paths and any leading `..`. **(verified)** `load("../../etc/passwd", "x")` is rejected with file and line attached.
2. Key the cache on the cleaned path.
3. Create one loader per run.
4. Copy the run's `ctx` and any other thread-locals into each load thread.
5. Pass helpers the same predeclared surfaces as flows.

Because frozen modules are race-free, the cache could be shared across parallel flows in a run. Use the `parallel` example for that.

## 2. Binding Go to Starlark

**`starlarkstruct.Module` vs custom `HasAttrs`**

- `starlarkstruct.Module{Name, Members StringDict}` is a thin `HasAttrs` that prints as `<module "http">` (`sg:starlarkstruct/module.go`). It fits stateless namespaces (`http.get`, `sql.query`) well.
- For values with state or computed attributes (a bound surface, a response), implement `starlark.HasAttrs`: `Attr(name) (Value, error)` and `AttrNames() []string`, plus the `Value` methods (`String`, `Type`, `Freeze`, `Truth`, `Hash`).
  - Returning `(nil, nil)` from `Attr` makes the interpreter produce a "no such field" error, with a spelling hint taken from `AttrNames`. **(verified)** Output: `response has no .jsn field or method (did you mean .json?)`. This is useful feedback for LLM authors.
- **Methods on result objects** **(verified)**: return `starlark.NewBuiltin("json", fn).BindReceiver(r)` from `Attr("json")`. Inside `fn`, `b.Receiver()` gives back the Go object. `r.status`, `r.text` and `r.json()["ok"]` all worked.
- `starlarkstruct.Struct` (`struct(a=1)`) is an immutable record. Bind it if authors need ad-hoc records (there are no classes).

**`UnpackArgs`** (`sg:starlark/unpack.go` L22-93)

- Takes alternating `"name", &var` pairs. A `?` suffix makes a parameter optional, and every parameter after it is implicitly optional. `??` additionally treats `None` as absent.
- Accepts positional or keyword arguments for each name. **(verified)** An unknown kwarg is an error: `http.get: unexpected keyword argument "timout"`.
- No `**kwargs` passthrough. Parameters like `def f(a, *args, **kw)` need manual code over `args`/`kwargs`.
- The `Unpacker` interface (`Unpack(v Value) error`) handles custom conversions.
- **Gotcha (verified):** a `*float64` target accepts only `Float` (`unpack.go` L280-284). `poll(..., timeout=5)` fails with `got int, want float`. LLM authors will write ints. **Recommendation:** define an `Unpacker` (for example a `Seconds`/`Duration` type) that accepts int or float via `starlark.AsFloat`. Use it for every numeric/duration parameter.
- Cosmetic: `UnpackArgs` prefixes errors with the function name, and `Backtrace()` adds `Error in <fn>:`. The result is `Error in poll: poll: ...`. Strip one of the two when presenting errors.

## 3. Callbacks from Go (`starlark.Call`)

- `starlark.Call(thread, fn, args, kwargs)` pushes a frame on `thread` and calls `fn.CallInternal`. Any non-`EvalError` error is wrapped with the current call stack (`sg:starlark/eval.go` L1197-1263). **(verified)** A Go `poll(fn, timeout=)` builtin calling a Starlark `lambda: http.get(url).status == 200` in a loop worked, including from inside a helper. The backtrace showed flow -> helper -> `poll`.
- **Thread-safety:** a `Thread` is single-goroutine. Its stack is a plain slice and `Steps` is a plain counter. Only `Cancel` and `Uncancel` are documented as safe from another goroutine (`eval.go` L86-106). So:
  - Call the lambda **synchronously on the builtin's goroutine**. Never call it from a background goroutine or a timer callback.
  - Implement waiting inside the builtin with `select { case <-ctx.Done(): case <-time.After(interval): }` between calls.
  - Frozen values (loaded helpers) may be shared across concurrently running threads. Unfrozen values must not be.
  - For parallel flows, use one `Thread` per flow.
- Steps spent inside a callback count against the same thread's step budget.

## 4. Cancellation, context, step limits

- `thread.Cancel(reason)` is goroutine-safe. Only the first reason is kept. The interpreter checks it at function calls and loop back-edges (`checkSteps` in `sg:starlark/interp.go` L696-718) and fails with `Starlark computation cancelled: <reason>`.
- "There may be a delay before the interpreter observes the cancellation if the thread is currently in a call to a built-in function" (`eval.go` L96-97). The interpreter cannot interrupt Go code.
- **No `context.Context` integration exists.** The pattern **(verified)**:
  ```go
  th.SetLocal("ctx", ctx)                           // before execution starts
  stop := context.AfterFunc(ctx, func() { th.Cancel(context.Cause(ctx).Error()) })
  defer stop()
  ```
  - Every blocking builtin (HTTP, SQL, terminal wait, poll sleep) must read `t.Local("ctx").(context.Context)` and honour it.
  - **(verified)** A busy `while True: pass` loop was cancelled by the `AfterFunc`. A builtin blocked in I/O returned `ctx.Err()`, and `errors.Is(err, context.DeadlineExceeded)` is true through the `EvalError`.
  - The cancel path's error is a fresh `fmt.Errorf`, so it is *not* `errors.Is`-able to the context error. Classify timeouts by checking `ctx.Err()` after the run.
- `SetLocal` "must not be called after execution begins" (`eval.go` L108-109). Locals are invisible to Starlark code.
- `SetMaxExecutionSteps(n)` sets a step limit; the default is unlimited (`MaxUint64`). On overflow it calls `OnMaxSteps` if set, otherwise `Cancel("too many steps")`. A "step" is roughly 10 per call or back-edge and "may change". **(verified)** `while True: x += 1` with a 1e6 limit stops with `Starlark computation cancelled: too many steps`.
  - Use it as a runaway-loop guard with a generous budget. Wall-clock limits belong to `ctx`.
  - Time spent inside Go builtins costs no steps.

## 5. Errors and backtraces

- `EvalError{Msg, CallStack, cause}` has `Backtrace()` and `Unwrap()` (`sg:starlark/eval.go` L243-287). `CallFrame` has `Name` and `Pos syntax.Position` (file, line, column).
- **(verified)** A Go builtin returning `&HTTPErr{500}` three calls deep produced:
  ```
  Traceback (most recent call last):
    flow_goerr.star:6:5: in <toplevel>
    flow_goerr.star:5:10: in main
    flow_goerr.star:3:13: in check
  Error in http.get: http error 500
  ```
  `errors.As(err, &*HTTPErr)` succeeds, so the engine can classify failures by typed Go errors.
- Static errors (parse/resolve) are **not** `EvalError`s. They are `syntax.Error` or `resolve.ErrorList` with positions.
- Starlark code cannot catch errors: "Starlark provides no mechanism by which errors can be handled within the language" (spec, *Module execution*). Any recoverable failure must be returned as a value or handled by a Go builtin (see section 8).

## 6. Static checks

**`syntax.Parse` + `resolve.File`**

- Use `(&syntax.FileOptions{...}).Parse(name, src, syntax.RetainComments)`, then `resolve.File(f, predeclared.Has, starlark.Universe.Has)` (`sg:resolve/resolve.go` L135).
  - `starlark.SourceProgramOptions` bundles parse, resolve and compile without executing.
  - The legacy `syntax.Parse` / `resolve.AllowX` globals are deprecated in favour of `FileOptions`.
- **Parsing stops at the first syntax error.** Resolution collects **all** errors in `resolve.ErrorList`. **(verified)** Three undefined names were reported in one pass, but **not in source order** (top-level references are reported first), so sort by position.
- What resolve catches **(verified)**:
  - undefined names, including ones referenced before a later `def` (forward references to defined functions are fine);
  - reassignment of globals (unless `GlobalReassign`);
  - `load` not at top level;
  - control flow at top level / `while` / `set` when not enabled.
- What it **does not** catch **(verified)**:
  - attribute names (`http.gett()` passes);
  - whether a `load`ed module exists or exports the named symbol;
  - call arity and kwarg names for builtins;
  - types.

  To cover these:
  - (a) Resolve each `load` statically against `.assay/helpers/` and execute or inspect the helper's globals.
  - (b) Write a small AST walk (`syntax.Walk`) that checks `surface.method(kw=...)` calls against a Go-side schema of each surface's methods and parameters. This catches `http.gett` and `timout=` before running.
- Closure gotcha **(verified to pass resolve)**: `n += 1` inside a nested `def` makes `n` a new local, because there is no `nonlocal`. It fails only at runtime. Document this in the author guide.

**`bazelbuild/buildtools/warn` in-process**

- API: `build.ParseDefault(name, data)` then `warn.FileWarnings(f, names, nil, warn.ModeWarn, nil)` (`bt:warn/warn.go` L349). It returns `[]*Finding` with line, category and message.
  - Bazel-specific checks key off `f.Type` (BUILD/.bzl), so on a generic file only the generic checks fire. **(verified)** It found unused `load` symbols, unused variables, unreachable statements and inconsistent `return` on a `.star` file.
- **Blocker 1 (verified):** buildtools has its **own parser** (`bt:build/`, a separate AST from go.starlark.net), and it **does not accept `while`**: `syntax error near True`. If we enable `While`, buildtools cannot lint those files. Either keep `while` off (recommended anyway), or treat a buildtools parse failure as "lint skipped" rather than an error.
- **Blocker 2 (verified):** `FileWarnings` calls `log.Printf` + **`os.Exit(1)`** on an unknown warning name (`bt:warn/warn.go` L370-373). Only pass names validated against `warn.AllWarnings`.
- Other costs: it parses a second time with a different AST, and it brings in protobuf deps. buildtools' `go.mod` pins an old `go.starlark.net` (2021), but MVS picks our newer one, so this is harmless.
- **Recommendation:** usable, but optional. Hand-pick a small allow-list (`load`, `unused-variable`, `unreachable`, `no-effect`, `return-value`, `uninitialized`, `function-docstring` for helpers). Treat its findings as warnings, not gates. The undefined-name and surface-schema checks on the go.starlark.net AST should stay the authoritative static check.

## 7. Docstrings and language options

**Docstrings**

- At runtime, `(*starlark.Function).Doc()` returns the first-statement string literal of a `def` (`sg:starlark/value.go` L760; `sg:internal/compile/compile.go` `docStringFromBody`). Other runtime metadata: `Name`, `Position`, `NumParams`, `Param(i)`, `ParamDefault(i)`, `HasVarargs` and `HasKwargs`. **(verified)**
- **Module docstrings are not exposed at runtime.** Read `f.Stmts[0]` as an `*syntax.ExprStmt` holding a `STRING` `*syntax.Literal` **(verified)**. The same works for `DefStmt.Body[0]` without executing anything.
- **Recommendation for `CATALOG.md`:** generate from the AST alone (parse each helper, take module and def docstrings plus parameter names and defaults from `DefStmt.Params`), skipping `_private` names. This needs no execution and no surface bindings. buildtools' `function-docstring-args` / `-return` checks can enforce a docstring format on helpers.

**Language options** (`sg:syntax/options.go`). All default to false.

| Option | Effect | Recommend |
|---|---|---|
| `Set` | `set()` builtin | **On**. Harmless, and authors expect sets. |
| `While` | `while` loops | **Off**. Waiting/polling belongs in a `poll()`/`wait_until()` builtin with timeouts and evidence. `while` also breaks buildtools parsing. The step limit still guards `for` over huge ranges. |
| `TopLevelControl` | `if`/`for`/`while` at top level | **Off** unless paired with `GlobalReassign`. **(verified)** `TopLevelControl` alone makes `x += 1` in a top-level loop a static error (`cannot reassign global x`). The `LegacyFileOptions` mapping ties all of these to one flag for that reason. |
| `GlobalReassign` | rebind top-level names | **Off**. |
| `Recursion` | allow recursive calls (otherwise a dynamic error `function f called recursively`, **verified**) | **Off**. Flows don't need it, and it is a cheap guard. |
| `LoadBindsGlobally` | deprecated | Off |

Overall recommendation: keep flows Bazel-style. Use a `def main():` (or named step functions) that the engine calls, with top-level code limited to `load` and definitions. This keeps every option above off except `Set`, and it gives a natural place for step and evidence hooks.

Bundled libraries worth binding: `go.starlark.net/lib/json` (`json.encode/decode/indent`; `starlarkjson` is its deprecated alias), `lib/time`, `lib/math`.

## 8. Python constructs an LLM will reach for

All of the following were run through the go.starlark.net parser **(verified)**. `class`, `try`, `except`, `with`, `import`, `raise`, `global`, `nonlocal`, `is`, `yield`, `del`, `async`, `await`, `from`, `as` are reserved words (`sg:syntax/scan.go` L204-222). The resulting error messages are unhelpful, for example `got with, want primary expression`. The engine should map these to targeted hints.

| Python | Parser says | Idiomatic substitute |
|---|---|---|
| `f"hi {x}"` | `got string literal, want newline` | `"hi %s" % x` or `"hi {}".format(x)` (both verified) |
| `with open(...) as f:` | `got with, want primary expression` | Engine-managed resources: surfaces opened and closed by the engine; helpers return values, and teardown is registered via a builtin (e.g. `defer(fn)` / `cleanup(fn)`) |
| `@decorator` | `unexpected input character '@'` | Plain higher-order call: `step("name", fn)` |
| `try: ... except:` | `got try, want primary expression` | No in-language error handling. Builtins return result values (`res.ok`, `res.status`), or the engine provides `expect_error(lambda: ...)` / `attempt(fn)` returning a result struct |
| `raise X` | `got raise, want ...` | `fail("msg")` (Universe builtin) or engine `assert_*` builtins |
| `class Foo:` | `got class, want ...` | `struct(a=1)`, dicts, or Go-defined types |
| `import json` | `got import, want ...` | Predeclared `json` module; `load("helpers.star", "name")` for helpers |
| `assert x == y` | `got int literal, want newline` (`assert` is an identifier in Go Starlark) | Bind `assert_eq(a, b)`, `expect(...)` builtins that also record evidence |
| `x is None` | `got is, want newline` | `x == None` |
| `2 ** 3` | `got '**', want newline` | `math.pow` from `lib/math`, or multiply |
| `(n := 3)` | parse error | Separate assignment |
| `global x` / `nonlocal` | parse error | Return values; mutable dict/list captured by closure (only in unfrozen values) |
| `n += 1` in nested def | **passes static check**, fails at runtime | Mutate a captured list/dict instead |

Present and Python-like **(verified)**: `def` and nested defs/closures, `lambda`, `*args` / `**kwargs`, list/dict comprehensions, conditional expressions, slicing with step, `%` and `.format`, `//` and `/`, `print` (routed through `Thread.Print`, so the engine can capture it as evidence).

## Recommendations for the engine design

1. **Loader:** a path-rooted, cleaned, per-run cache over `.assay/helpers/`, based on `example_test.go`, copying `ctx` into load threads. Helpers are stateless by construction (frozen).
2. **Surfaces:** `starlarkstruct.Module` for namespaces, custom `HasAttrs` with `BindReceiver` builtins for results. Use a shared `Unpacker` for numbers and durations (int or float).
3. **Polling:** a Go builtin that calls `starlark.Call` synchronously and sleeps via `select` on `ctx`. Leave `while` off.
4. **Cancellation:** `ctx` in a thread-local, `context.AfterFunc(ctx, th.Cancel)`, a step budget as a backstop, and every blocking builtin honouring `ctx`.
5. **Errors:** typed Go errors from builtins, classified with `errors.As` through `EvalError`. Show `Backtrace()` with the duplicate `fn:` prefix removed.
6. **Static check pipeline:** go.starlark.net parse, then `resolve.File` (all errors, sorted), then a custom AST pass:
   - `load` targets and symbols exist under `.assay/helpers/`;
   - surface method names and kwargs match a Go-side schema;
   - friendly rewrites of Python-construct parse errors;
   - optionally, an allow-listed buildtools `warn` pass as non-blocking warnings.
7. **Options:** `Set: true`, everything else off. Flows define `main()` (or steps) that the engine invokes.
8. **CATALOG.md:** generated from the AST (module and def docstrings, parameters), with no execution.
