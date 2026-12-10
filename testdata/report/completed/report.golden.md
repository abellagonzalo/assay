# QA report: run 20261204-164137-krfr

local · 1.3s · 2026-12-04 16:41:37Z · run 20261204-164137-krfr · assay v0.4.0

Flows from: `8489a7e2c1f0b9d3a4e5f60718293a4b5c6d7e8f` (local checkout, uncommitted changes)

> [!WARNING]
> - **Insecure TLS:** surface `api` skipped certificate verification on 3 calls, first [F2 E1](#f2-e1).

| # | Flow | Goal | Verdict |
|---|---|---|---|
| [F1](#f1) | a/fail | Fails. | ❌ fail |
| [F2](#f2) | a/pass | Passes. | ✅ pass |
| [F3](#f3) | b/err | Errors \| with a pipe. | ⚠️ error |
| [F4](#f4) | c/skip | Needs the database. | ⏭️ skipped |

## Findings

- ⚠️ [F1](#f1) a/fail: cleanup `boom("ord-20261204-164137-krfr-94468f-1")` (registered event #7) failed at event #14: .assay/flows/a/fail.star:4:9: fail: HTTP 500 · event #15
  - Leftovers: `ord-20261204-164137-krfr-94468f-1`

## Contents

- [F1: a/fail — Fails.](#f1) ❌ fail
- [F2: a/pass — Passes.](#f2) ✅ pass
- [F3: b/err — Errors \| with a pipe.](#f3) ⚠️ error
- [F4: c/skip — Needs the database.](#f4) ⏭️ skipped

## <a id="f1"></a>F1: a/fail — Fails. — ❌ fail

**Steps**

1. _untitled_
2. Check
3. ~~Later~~

**Expected result**

1. list: contains "c"

**Actual result**

1. ❌ list: got ["a","b"] (expected to contain "c") (event #10)

   ```json
   [
     "a",
     "b"
   ]
   ```

**Evidence**

### Step 1: _untitled_ — 0ms

- ⚠️ warning: verify does work before its first ctx.step, so it is recorded in an untitled step at `.assay/flows/a/fail.star:7:28` — `implicit_step` · event #4
  - hint: start verify with ctx.step("…") to title its first step
- uid `ord-20261204-164137-krfr-94468f-1` · event #6
- cleanup registered: `boom("ord-20261204-164137-krfr-94468f-1")` · event #7

### Step 2: Check — 0ms

Only checks, given under Actual result.

### ~~Step 3: Later~~ — not reached

### Cleanup — 0ms

- ❌ cleanup `boom("ord-20261204-164137-krfr-94468f-1")` cleanup_failed: .assay/flows/a/fail.star:4:9: fail: HTTP 500 · registered event #7 · event #14

## <a id="f2"></a>F2: a/pass — Passes. — ✅ pass

**Requirement:** Echo prints what it is given

**Pre-conditions**

1. The shell has echo

**Test data**

- The word hello
- uid `cust` → `cust-20261204-164137-krfr-da8470-1`

**Notes:** The poll waits for the health check.

**Steps**

Setup: Create the customer

1. Echo

**Expected result**

1. stdout: contains "hello"
2. poll every 1ms for up to 30s matches

**Actual result**

1. ✅ stdout: "hello\n" ([E2](#f2-e2))
2. ✅ poll: matched on attempt 2, `Response(status = 200, text = "up")` ([E4](#f2-e4))

**Evidence**

### Setup — 2ms

- uid `cust-20261204-164137-krfr-da8470-1` · event #19
- cleanup registered: `ctx.log("cust-20261204-164137-krfr-da8470-1")` · event #20

#### <a id="f2-e1"></a>E1: Create the customer

🤖 event #21 · 16:41:37 · 201 Created · 2ms

```http
POST /customers HTTP/1.1
Host: api.local
Content-Type: application/json

{
  "id": "cust-20261204-164137-krfr-da8470-1"
}
```

```http
HTTP/1.1 201 Created

{
  "ok": true
}
```

### Step 1: Echo — 274ms

#### <a id="f2-e2"></a>E2: $ echo hello

🤖 event #26 · 16:41:37 · exit 0 · 2ms

```console
$ echo hello
hello
```

#### <a id="f2-e3"></a>E3: done

🤖 event #29 · 16:41:37

```json
{
  "x": 1
}
```

#### <a id="f2-e4"></a>E4: poll every 1ms for up to 30s: matched after 2 attempts

🤖 event #30 · 16:41:37 · 1ms · last value `Response(status = 200, text = "up")`

<details>
<summary>1 earlier attempt</summary>

_Attempt 1_ at 0ms: not matched, value `Response(status = 503, text = "")` · event #33

**GET /health → 503**

🤖 event #31 · 16:41:37 · 503 Service Unavailable · 0ms

```http
GET /health HTTP/1.1
Host: api.local
```

```http
HTTP/1.1 503 Service Unavailable
```

</details>

_Attempt 2_ at 1ms: matched, value `Response(status = 200, text = "up")` · event #36

**GET /health → 200**

🤖 event #34 · 16:41:37 · 200 OK · 0ms

```http
GET /health HTTP/1.1
Host: api.local
```

```http
HTTP/1.1 200 OK

up
```

### Cleanup — 0ms

#### <a id="f2-e5"></a>E5: cust-20261204-164137-krfr-da8470-1

🤖 event #40 · 16:41:37

- ✅ cleanup `ctx.log("cust-20261204-164137-krfr-da8470-1")` ok · registered event #20 · event #41

## <a id="f3"></a>F3: b/err — Errors \| with a pipe. — ⚠️ error

**Steps**

1. Run

**Expected result**

_No checks._

**Actual result**

1. ⚠️ error (environment): .assay/flows/b/err.star:5:14: shell.run: connection refused ⏎ in verify ([E1](#f3-e1))

**Evidence**

### Step 1: Run — 2ms

#### <a id="f3-e1"></a>❌ E1: $ echo '\`\`\`' && false

🤖 event #46 · 16:41:37 · exit 1 · 2ms · ❌ connection refused

````console
$ echo '```' && false
```
````

## <a id="f4"></a>F4: c/skip — Needs the database. — ⏭️ skipped

Skipped: surface "db" is not bound in environment "local" (event #52)

<sub>Exhibits leave out the engine's own arguments; the full evidence is in `events.jsonl`, and `assay show eN` prints event #N.</sub>
