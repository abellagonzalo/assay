# QA report: run 20261204-164137-krfr

local · 1.3s · 2026-12-04 16:41:37Z · run 20261204-164137-krfr · assay v0.4.0

Flows from: `8489a7e2c1f0b9d3a4e5f60718293a4b5c6d7e8f` (local checkout, uncommitted changes)

> [!WARNING]
> - **Insecure TLS:** surface `api` skipped certificate verification on 3 calls, first [e21](#e21).

| Flow | Goal | Verdict |
|---|---|---|
| [a/fail](#flow-a/fail) | Fails. | ❌ fail |
| [a/pass](#flow-a/pass) | Passes. | ✅ pass |
| [b/err](#flow-b/err) | Errors \| with a pipe. | ⚠️ error |
| [c/skip](#flow-c/skip) | Needs the database. | ⏭️ skipped |

## Findings

- ⚠️ <a id="e15"></a>[a/fail](#flow-a/fail): cleanup `boom("ord-20261204-164137-krfr-94468f-1")` (registered [e7](#e7)) failed at [e14](#e14): .assay/flows/a/fail.star:4:9: fail: HTTP 500 ([e15](#e15))
  - Leftovers: `ord-20261204-164137-krfr-94468f-1`

## <a id="flow-a/fail"></a>a/fail — ❌ fail

> Fails.

**Expected result**

1. list: contains "c"

**Actual result**

1. ❌ list: got ["a","b"] (expected to contain "c") ([e10](#e10))

   ```json
   [
     "a",
     "b"
   ]
   ```

Not reached: Step: Later ([e12](#e12))

**Evidence**

<details>
<summary>1 step passed</summary>

- <a id="e4"></a>⚠️ warning: verify does work before its first ctx.step, so it is recorded in an untitled step at `.assay/flows/a/fail.star:7:28` — `implicit_step` ([e4](#e4))
  - hint: start verify with ctx.step("…") to title its first step

### <a id="e5"></a>Before the first step — 0ms

- <a id="e6"></a>uid `ord-20261204-164137-krfr-94468f-1` ([e6](#e6))
- <a id="e7"></a>cleanup registered: `boom` with `["ord-20261204-164137-krfr-94468f-1"]` ([e7](#e7))

</details>

### <a id="e9"></a>Step: Check — 0ms

- <a id="e10"></a>❌ list contains "c": $[?]: expected "c", got none of "a", "b" ([e10](#e10))
  <details><summary>actual</summary>

  ```json
  [
    "a",
    "b"
  ]
  ```

  </details>

### <a id="e12"></a>~~Step: Later~~ — not reached ([e12](#e12))

### Cleanup

- <a id="e14"></a>❌ `boom` cleanup_failed (registered [e7](#e7)): .assay/flows/a/fail.star:4:9: fail: HTTP 500 ([e14](#e14))

## <a id="flow-a/pass"></a>a/pass — ✅ pass

> Passes.

**Expected result**

1. stdout: contains "hello"
2. poll every 1ms for up to 30s matches

**Actual result**

1. ✅ stdout: "hello\n" ([e28](#e28))
2. ✅ poll: matched on attempt 2, `Response(status = 200, text = "up")` ([e30](#e30))

<details>
<summary>Evidence</summary>

### Setup — 2ms

- <a id="e19"></a>uid `cust-20261204-164137-krfr-da8470-1` ([e19](#e19))
- <a id="e20"></a>cleanup registered: `ctx.log` with `["cust-20261204-164137-krfr-da8470-1"]` ([e20](#e20))
- <a id="e21"></a>✅ `api.post` POST /customers → 201 — 2ms (<a id="e22"></a>[e21](#e21))
  <details><summary>payload</summary>

  ```json
  {
    "args": {
      "json": {
        "id": "cust-20261204-164137-krfr-da8470-1"
      },
      "path": "/customers"
    },
    "detail": {
      "tls_insecure": true,
      "url": "https://api.local/customers"
    },
    "result": {
      "status": 201
    }
  }
  ```

  `text`:

  ```json
  {
    "ok": true
  }
  ```

  </details>

### <a id="e25"></a>Step: Echo — 274ms

- <a id="e26"></a>✅ `shell.run` run [echo hello] — 2ms (<a id="e27"></a>[e26](#e26))
  <details><summary>payload</summary>

  ```json
  {
    "args": {
      "cmd": [
        "echo",
        "hello"
      ]
    },
    "detail": {
      "argv": [
        "echo",
        "hello"
      ]
    },
    "result": {
      "exit_code": 0,
      "stderr": "",
      "stdout": "hello\n"
    }
  }
  ```

  </details>

- <a id="e28"></a>✅ stdout contains "hello" ([e28](#e28))
  <details><summary>actual</summary>

  ```json
  "hello\n"
  ```

  </details>

- <a id="e29"></a>log: done ([e29](#e29))
  <details><summary>data</summary>

  ```json
  {
    "x": 1
  }
  ```

  </details>

- <a id="e30"></a>poll every 1ms for up to 30s: matched after 2 attempts, 1ms, last value `Response(status = 200, text = "up")` (<a id="e37"></a>[e30](#e30))
  <details>
  <summary>1 earlier attempt</summary>

  - <a id="e33"></a>attempt 1 at 0ms: not matched, value `Response(status = 503, text = "")` ([e33](#e33))
    - <a id="e31"></a>✅ `api.get` GET /health → 503 — 0ms (<a id="e32"></a>[e31](#e31))
      <details><summary>payload</summary>

      ```json
      {
        "args": {
          "path": "/health"
        },
        "detail": {
          "tls_insecure": true,
          "url": "https://api.local/health"
        },
        "result": {
          "status": 503,
          "text": ""
        }
      }
      ```

      </details>

  </details>

  - <a id="e36"></a>attempt 2 at 1ms: matched, value `Response(status = 200, text = "up")` ([e36](#e36))
    - <a id="e34"></a>✅ `api.get` GET /health → 200 — 0ms (<a id="e35"></a>[e34](#e34))
      <details><summary>payload</summary>

      ```json
      {
        "args": {
          "path": "/health"
        },
        "detail": {
          "tls_insecure": true,
          "url": "https://api.local/health"
        },
        "result": {
          "status": 200,
          "text": "up"
        }
      }
      ```

      </details>

### Cleanup

- <a id="e41"></a>✅ `ctx.log` ok (registered [e20](#e20)) ([e41](#e41))
  - <a id="e40"></a>log: cust-20261204-164137-krfr-da8470-1 ([e40](#e40))

</details>

## <a id="flow-b/err"></a>b/err — ⚠️ error

> Errors \| with a pipe.

**Expected result**

_No checks._

**Actual result**

1. ⚠️ error (environment): .assay/flows/b/err.star:5:14: shell.run: connection refused ⏎ in verify ([e46](#e46))
   - ❌ `shell.run` run echo '\`\`\`' && false: connection refused — 2ms ([e46](#e46))
     <details><summary>payload</summary>

     ````json
     {
       "args": {
         "cmd": "echo '```' && false"
       },
       "detail": {
         "argv": [
           "sh",
           "-c",
           "echo '```' && false"
         ]
       },
       "error": "connection refused",
       "result": {
         "exit_code": 1,
         "stderr": "",
         "stdout": "```\n"
       }
     }
     ````

     </details>

**Evidence**

### <a id="e45"></a>Step: Run — 2ms

- <a id="e46"></a>❌ `shell.run` run echo '\`\`\`' && false: connection refused — 2ms (<a id="e47"></a>[e46](#e46))
  <details><summary>payload</summary>

  ````json
  {
    "args": {
      "cmd": "echo '```' && false"
    },
    "detail": {
      "argv": [
        "sh",
        "-c",
        "echo '```' && false"
      ]
    },
    "error": "connection refused",
    "result": {
      "exit_code": 1,
      "stderr": "",
      "stdout": "```\n"
    }
  }
  ````

  </details>

## <a id="flow-c/skip"></a>c/skip — ⏭️ skipped

> Needs the database.

<a id="e52"></a>Skipped: surface "db" is not bound in environment "local" ([e52](#e52))

<sub>Payloads are trimmed here; the full data is in `events.jsonl`.</sub>
