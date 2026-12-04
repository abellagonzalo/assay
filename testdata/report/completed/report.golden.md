# assay run 20261204-164137-krfr

- **Environment:** local
- **Outcome:** completed
- **Engine:** v0.4.0
- **Commit:** `8489a7e2c1f0b9d3a4e5f60718293a4b5c6d7e8f` (with uncommitted changes)
- **Started:** 2026-12-04 16:41:37Z
- **Duration:** 1.3s

> **Insecure TLS:** surface `api` skipped certificate verification on 3 calls, first [e21](#e21).

## Findings

- <a id="e15"></a>**e15** [a/fail](#flow-a/fail): cleanup `boom("ord-20261204-164137-krfr-94468f-1")` (registered [e7](#e7)) failed at [e14](#e14): .assay/flows/a/fail.star:4:9: fail: HTTP 500
  - Leftovers: `ord-20261204-164137-krfr-94468f-1`

## Summary

1 pass, 1 fail, 1 error, 1 skipped

| Flow | Verdict | Duration | Reason |
| --- | --- | --- | --- |
| [a/fail](#flow-a/fail) | ❌ fail | 0ms | expectation "list" failed: $\[?\]: expected "c", got none of "a", "b" |
| [a/pass](#flow-a/pass) | ✅ pass | 1.3s |  |
| [b/err](#flow-b/err) | ⚠️ error | 2ms | environment: .assay/flows/b/err.star:5:14: shell.run: connection refused ⏎ in verify |
| [c/skip](#flow-c/skip) | ⏭️ skipped | 0ms | surface "db" is not bound in environment "local" |

## <a id="flow-a/fail"></a>a/fail — ❌ fail

> Fails.

**Failure** at [e10](#e10):

```text
expect(…, "list").to_contain:
$[?]: expected "c", got none of "a", "b"
expected: "c"
actual:   ["a","b"]
```

- <a id="e4"></a>**e4** warning `implicit_step`: verify does work before its first ctx.step, so it is recorded in an untitled step at `.assay/flows/a/fail.star:7:28`
  - hint: start verify with ctx.step("…") to title its first step

### <a id="e5"></a>Before the first step

- <a id="e6"></a>**e6** uid `ord-20261204-164137-krfr-94468f-1`
- <a id="e7"></a>**e7** cleanup registered: `boom` with `["ord-20261204-164137-krfr-94468f-1"]`

### <a id="e9"></a>Step: Check

- <a id="e10"></a>**e10** ❌ expect `list` to_contain `"c"`: $\[?\]: expected "c", got none of "a", "b"
  <details><summary>actual</summary>

  ```json
  [
    "a",
    "b"
  ]
  ```

  </details>

### <a id="e12"></a>~~Step: Later~~

*Not reached* ([e12](#e12)).

### Cleanup

- <a id="e14"></a>**e14** ❌ `boom` cleanup_failed (registered [e7](#e7)): .assay/flows/a/fail.star:4:9: fail: HTTP 500

## <a id="flow-a/pass"></a>a/pass — ✅ pass

> Passes.

<details>
<summary>Setup — 2ms</summary>

- <a id="e19"></a>**e19** uid `cust-20261204-164137-krfr-da8470-1`
- <a id="e20"></a>**e20** cleanup registered: `ctx.log` with `["cust-20261204-164137-krfr-da8470-1"]`
- <a id="e21"></a>**e21** ✅ `api.post` POST /customers → 201 — 2ms (<a id="e22"></a>[e22](#e22))
  <details><summary>payload</summary>

  ```json
  {
    "args": {
      "check": true,
      "json": {
        "id": "cust-20261204-164137-krfr-da8470-1"
      },
      "path": "/customers",
      "timeout": "30s"
    },
    "detail": {
      "tls_insecure": true,
      "url": "https://api.local/customers"
    },
    "result": {
      "headers": {
        "Content-Type": [
          "application/json"
        ]
      },
      "status": 201,
      "text": "{\"ok\":true}"
    }
  }
  ```

  </details>

</details>

### <a id="e25"></a>Step: Echo

- <a id="e26"></a>**e26** ✅ `shell.run` run \[echo hello\] — 2ms (<a id="e27"></a>[e27](#e27))
  <details><summary>payload</summary>

  ```json
  {
    "args": {
      "check": true,
      "cmd": [
        "echo",
        "hello"
      ],
      "timeout": "30s"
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

- <a id="e28"></a>**e28** ✅ expect `stdout` to_contain `"hello"`
  <details><summary>actual</summary>

  ```json
  "hello\n"
  ```

  </details>

- <a id="e29"></a>**e29** log: done
  <details><summary>data</summary>

  ```json
  {
    "x": 1
  }
  ```

  </details>

- <a id="e30"></a>**e30** poll every 1ms for up to 30s: <a id="e37"></a>matched after 2 attempts, 1ms, last value `Response(status = 200, text = "up")` ([e37](#e37))
  <details>
  <summary>1 earlier attempt</summary>

  - <a id="e33"></a>**e33** attempt 1 at 0ms: not matched, value `Response(status = 503, text = "")`
    - <a id="e31"></a>**e31** ✅ `api.get` GET /health → 503 — 0ms (<a id="e32"></a>[e32](#e32))
      <details><summary>payload</summary>

      ```json
      {
        "args": {
          "check": true,
          "path": "/health",
          "timeout": "30s"
        },
        "detail": {
          "tls_insecure": true,
          "url": "https://api.local/health"
        },
        "result": {
          "headers": {},
          "status": 503,
          "text": ""
        }
      }
      ```

      </details>

  </details>

  - <a id="e36"></a>**e36** attempt 2 at 1ms: matched, value `Response(status = 200, text = "up")`
    - <a id="e34"></a>**e34** ✅ `api.get` GET /health → 200 — 0ms (<a id="e35"></a>[e35](#e35))
      <details><summary>payload</summary>

      ```json
      {
        "args": {
          "check": true,
          "path": "/health",
          "timeout": "30s"
        },
        "detail": {
          "tls_insecure": true,
          "url": "https://api.local/health"
        },
        "result": {
          "headers": {},
          "status": 200,
          "text": "up"
        }
      }
      ```

      </details>

### Cleanup

- <a id="e41"></a>**e41** ✅ `ctx.log` ok (registered [e20](#e20))
  - <a id="e40"></a>**e40** log: cust-20261204-164137-krfr-da8470-1

## <a id="flow-b/err"></a>b/err — ⚠️ error

> Errors \| with a pipe.

**Error (environment)** at [e46](#e46):

```text
.assay/flows/b/err.star:5:14: shell.run: connection refused
  in verify
```

### <a id="e45"></a>Step: Run

- <a id="e46"></a>**e46** ❌ `shell.run` run echo '\`\`\`' \&\& false: connection refused — 2ms (<a id="e47"></a>[e47](#e47))
  <details><summary>payload</summary>

  ````json
  {
    "args": {
      "check": true,
      "cmd": "echo '```' && false",
      "timeout": "30s"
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

Skipped ([e52](#e52)): surface "db" is not bound in environment "local"

