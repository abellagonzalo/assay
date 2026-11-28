# Research: reaching in-cluster surfaces from a laptop, in-process

Ticket: [#2](https://github.com/abellagonzalo/assay/issues/2) — *Can the engine reach in-cluster surfaces from a laptop in-process?*
Date: 2026-11-28. Status: findings + recommendation for the v1 spec. No code.

## TL;DR

- **Yes.** A cgo-free Go binary that embeds `k8s.io/client-go` can port-forward to a pod and read a `Secret` using the exact kubeconfig that an access proxy such as Teleport writes with `tsh kube login`. That kubeconfig authenticates through a client-go **exec credential plugin** (`tsh kube credentials ...`). client-go runs the plugin itself, caches the short-lived client certificate until it expires, and re-runs the plugin when it does. To the engine it looks the same as `kubectl`.
- **What "in-process" means here:** the tunnel and the API calls run in-process. Getting the credential does not. client-go starts the `tsh` binary as a subprocess, just as kubectl does, so `tsh` must be on `PATH` and the user must have an active `tsh login`. This is a dependency on the user's environment, not on cgo, and it leaves the engine proxy-agnostic.
- **RBAC needed:** port-forward needs `pods/portforward` with **both `create` and `get`**. kubectl tries WebSockets first, which opens with HTTP GET, and falls back to SPDY, which uses POST. Resolving a Service to a pod needs `get services` and `list pods`. Secret reading needs `get secrets`. The built-in `edit` role grants all of these. The built-in `view` role grants **no** secret access and no port-forward. A QA engineer often has `view`-like access on staging, so we cannot assume they have these permissions.
- **Recommendation:** v1 should express a K8s-reached surface as an **optional `via: k8s-port-forward` transport** on an ordinary HTTP/SQL surface binding in the environment profile. Flows never see it. The engine opens the tunnel through client-go during pre-flight, checks RBAC with `SelfSubjectAccessReview`, and rewrites the endpoint to `127.0.0.1:<random>`. **Defer `${k8s-secret:}` from v1.** `${cmd:kubectl get secret ... | base64 -d}` (or `${env:}`) already covers it with no new RBAC assumptions. Revisit it once the transport has proved itself.

## 1. Does client-go work against a Teleport-issued kubeconfig?

### 1.1 What `tsh kube login` writes

`tsh kube login <kube-cluster>` writes a kubeconfig context per cluster (`--set-context-name` defaults to `{{.ClusterName}}-{{.KubeName}}`; `--all` writes one for every cluster the user may access) [tsh reference; `tsh help kube login`, tsh v18.9.1]. On a real laptop (anonymised), the generated `users[].user` entry is an **exec credential plugin**, not an embedded certificate:

```yaml
users:
- name: <teleport-cluster>-<kube-cluster>
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: tsh
      args: [kube, credentials, --kube-cluster=<kube>, --teleport-cluster=<tc>, --proxy=<proxy-host>:443]
      interactiveMode: IfAvailable
      provideClusterInfo: false
```

`tsh kube credentials` has the flags `--teleport-cluster` and `--kube-cluster` ("Name of the Kubernetes cluster to get credentials for") [`tsh help kube credentials`]. Teleport adopted exec-plugin mode so that "kubectl runs tsh … to get the TLS credentials on each run", which also lets tsh prompt for re-login when certs expire [gravitational/teleport PR #4769]. Teleport's own FAQ says the generated kubeconfig works with any standard kubeconfig consumer [Teleport Kubernetes access FAQ].

### 1.2 What client-go does with it

The exec plugin is a client-go feature, not a kubectl feature: "`k8s.io/client-go` and tools using it such as `kubectl` and `kubelet` are able to execute an external command to receive user credentials" [K8s docs: client-go credential plugins]. Facts from the docs and from `plugin/pkg/client/auth/exec/exec.go`:

| Concern | Behaviour | Source |
|---|---|---|
| How the plugin runs | `exec.Command(a.cmd, a.args...)` + `cmd.Run()` in `refreshCredsLocked()`. Plain `os/exec`, no cgo. | exec.go |
| Short-lived certs | The plugin may return `clientCertificateData`/`clientKeyData` (PEM). client-go wires them in through a TLS `GetCert` callback (`transport.GetCertHolder{GetCert: a.cert}`). | docs; exec.go `UpdateTransportConfig`, `cert()` |
| Caching | "If an expiry is included, the bearer token and TLS credentials are cached until the expiry time is reached, or if the server responds with a 401 HTTP status code, or when the process exits." | docs; exec.go `getCreds`/`credsExpired` |
| Refresh on 401 | `RoundTrip` checks `res.StatusCode == http.StatusUnauthorized` and calls `maybeRefreshCreds()`, which re-runs the plugin. | exec.go |
| Rotation side-effect | "If the plugin returns a different certificate and key on a subsequent call, `k8s.io/client-go` will close existing connections with the server to force a new TLS handshake." | docs |
| Interactivity | `interactiveMode: IfAvailable` runs the plugin whether or not stdin is a TTY. If stdin is a terminal, the plugin gets it (`cmd.Stdin = a.stdin`), which is how tsh can prompt for login or MFA. `Always` fails when there is no TTY. | docs; exec.go `isInteractive()` |

**Conclusion:** load the kubeconfig with the standard `clientcmd` loading rules (honour `KUBECONFIG` and the context name). Then `rest.Config` → `kubernetes.Clientset` and the port-forward dialer all inherit Teleport authentication for free. client-go is pure Go, so it does not threaten the static, cgo-free goal. The cost is binary size and dependency weight, not portability.

### 1.3 Port-forward mechanics in client-go

- `k8s.io/client-go/tools/portforward`: `New(dialer, ports, stopChan, readyChan, out, errOut)` / `NewOnAddresses(...)`. A port spec `:5000` or `0:5000` "selects a random available local port". `GetPorts()` returns the bound ports once `Ready` is closed [client-go `portforward.go`].
- It forwards to **one pod**, not to a Service. kubectl handles `svc/NAME` by resolving it to an attachable pod (`AttachablePodForObjectFn`) and translating the service port to the target port (`translateServicePortToTargetPort`). The help text says "a pod will be selected automatically" [kubectl `pkg/cmd/portforward/portforward.go`]. The engine must do the same: read the Service, list pods by selector, pick a Ready pod, and map the port.
- Transport: kubectl builds a WebSocket dialer (`NewSPDYOverWebsocketDialerForStreaming`) and an SPDY dialer, and wraps them in `NewFallbackDialerForStreaming(tunneling, spdy, func(err) bool { return IsUpgradeFailure(err) || IsHTTPSProxyError(err) })`. WebSockets are "always attempted first, falling back to SPDY" [kubectl portforward.go; client-go `fallback_dialer.go`]. Since Kubernetes 1.31, kubectl uses WebSockets for streaming by default (`PortForwardWebsockets` beta, on by default) [K8s blog "WebSockets transition", KEP-4006]. **The engine should copy this exact dialer construction** so it behaves the same as the user's kubectl through any intermediary.

### 1.4 Through Teleport specifically

- Teleport records and audits `kubectl` sessions and activity [Teleport K8s access intro].
- **Per-session MFA:** if a role requires it, each `kubectl` call is a "session" that needs its own MFA check. A `tsh proxy kube` run needs one check, valid for up to 5 minutes, and certificates already issued stay usable until they expire. "Only `kubectl` supports per-session WebAuthn authentication for Kubernetes" [Teleport per-session MFA docs]. For the engine: with `interactiveMode: IfAvailable` and a TTY, `tsh kube credentials` can prompt, and the engine is a single long-lived process, so one prompt covers the run. This is **unverified** for a non-kubectl client-go program. Workaround: run under `tsh proxy kube --exec` (it "reexec[s] into a new shell with $KUBECONFIG already pointed to our config file" [`tsh help proxy kube`]), which needs no engine change.
- WebSockets and RBAC through Teleport: Teleport's troubleshooting guide documents that the WebSocket client "always sends a GET". RBAC that allows only `create` on `pods/exec` therefore breaks, and the fix is to allow `get` [Teleport K8s troubleshooting]. The same applies to `pods/portforward`, since it uses the same upgrade path.

## 2. Alternatives and trade-offs (single static, cgo-free binary)

| Option | How | Pros | Cons |
|---|---|---|---|
| **A. Embedded client-go (recommended)** | kubeconfig → client-go port-forward and Secret read in-process | One binary. Proxy-agnostic (Teleport, cloud IAM exec plugins, plain certs all work). Random local ports. Lifecycle tied to the run. Pre-flight can `SelfSubjectAccessReview`. Same dialer as kubectl. | Large dependency tree and bigger binary. Must re-implement svc→pod selection. Pins a client-go minor version (skew policy ±1 with the API server). |
| B. Shell out to `kubectl port-forward` | spawn `kubectl port-forward svc/x :port`, parse "Forwarding from 127.0.0.1:NNNN" | Zero K8s code. Inherits kubectl's svc→pod logic. | Needs kubectl on PATH. Parsing stdout is brittle. Process supervision and orphan cleanup on crash. Harder to report precise errors. |
| C. Teleport Go client / `tsh proxy kube` | link Teleport's `api` module, or require a running `tsh proxy kube` | Native MFA handling. | Couples the engine to one vendor. Heavy dependency. `tsh proxy kube` is just a different kubeconfig, so option A already works under it. |
| D. User-managed tunnel | user runs `kubectl port-forward` (or similar) and the environment points at `localhost:port` | Zero engine work. Works today. | Manual, error-prone, ports collide, nothing checks it in pre-flight. |
| E. API-server service proxy (HTTP only) | `.../services/<svc>:<port>/proxy/...` through client-go REST | No tunnel. | HTTP only (no SQL). Needs `services/proxy`. Rewrites paths and headers. Not representative of real client traffic. |

Option D stays valid as an escape hatch: any surface whose endpoint is `localhost` already works, so A is additive.

## 3. RBAC: what is needed, and is it realistic for a QA engineer on staging?

From the bootstrap policy (`plugin/pkg/auth/authorizer/rbac/bootstrappolicy/policy.go`):

- `edit` (and `admin`) grant read verbs (`get`, `list`, `watch`) on `pods/attach`, `pods/proxy`, `pods/exec`, `pods/portforward`, `secrets`, `services/proxy` ("Allow read on escalating resources"), and write verbs (`create`, …) on `pods/exec` and `pods/portforward`.
- `view` is "Read-only access to non-escalating resources". Its rules **never list `secrets`** or the pod streaming subresources.

Minimum the engine needs, per namespace:

| Capability | Rules |
|---|---|
| Port-forward to a Service | `get services`; `list pods`; `get`, `create` on `pods/portforward` |
| `${k8s-secret:ns/name/key}` | `get secrets` (ideally scoped by `resourceNames`) |

**Realism:** the stock read-only role a QA engineer is most likely to get (`view`) allows **neither**. Port-forward is often granted on staging. Secret read is the most sensitive grant in a namespace, is frequently withheld, and access proxies can narrow it further: Teleport roles can restrict `kubernetes_resources` by kind, namespace, name and verb [Teleport K8s access controls]. Treat both as *possible but not assumable*, and make the engine **check up front**: one `SelfSubjectAccessReview` per needed (verb, resource, namespace) in pre-flight, failing with an actionable message such as "you need `get pods/portforward` in `ns`" rather than a mid-flow 403.

## 4. Recommendation for the v1 spec

1. **Surface binding grows an optional transport, not a new surface type.** Sketch (illustrative, not final syntax):
   ```yaml
   environments:
     staging:
       surfaces:
         orders_db:
           kind: sql
           dsn: postgres://qa:${env:ORDERS_DB_PW}@{endpoint}/orders
           via:
             k8s-port-forward:
               context: <kube-context>   # optional; default = current-context
               namespace: orders
               target: svc/orders-db     # svc/NAME or pod/NAME
               port: 5432
   ```
   The engine opens the forward on a random local port before the flow, substitutes `{endpoint}` with `127.0.0.1:<port>`, and tears it down at the end of the run. Flows stay environment-agnostic, which matches the GLOSSARY definition of *Environment*.
2. **Pre-flight** checks: the kubeconfig and context resolve, the credential plugin succeeds (this triggers `tsh` login or MFA up front, before any step runs), the RBAC checks from §3 pass, and the target resolves to a Ready pod.
3. **Dialer parity:** use the kubectl dialer construction (WebSocket first, SPDY fallback on upgrade or proxy errors).
4. **`${k8s-secret:}`: not in v1.** Reasons: it needs `get secrets`, which is the least likely grant. `${cmd:kubectl get secret -n ns name -o jsonpath='{.data.key}' | base64 -d}` covers it today at the cost of a kubectl dependency for that one case. It adds a second K8s feature to spec and test. Revisit after v1 if `${cmd:}` usage shows demand. If added later, it should reuse the same kubeconfig/context plumbing as the transport.
5. **Escape hatch:** document "start your own tunnel and point the surface at localhost" as a supported pattern.

## 5. Open risks

- **Per-session MFA with a non-kubectl client-go program** is undocumented by Teleport. It should work with a TTY and `interactiveMode: IfAvailable`, but needs a spike against an MFA-enforcing role. Fallback: `tsh proxy kube --exec`.
- **Long runs vs cert expiry:** certs are re-fetched on expiry or 401, but a *new* cert makes client-go close existing connections. A tunnel that is open when the cert rotates will drop. Mitigation: reconnect the forward transparently, or keep runs short. Needs a spike.
- **Tunnel liveness:** a port-forward targets one pod. A pod restart or rollout mid-run breaks the tunnel. Proxies may also impose idle timeouts on streams. The engine should detect broken forwards and either re-resolve and reconnect or fail the step with a clear cause.
- **RBAC variance across orgs and clusters:** see §3. Pre-flight access reviews turn this into a clear error, but cannot fix it.
- **Binary size and dependency churn** from client-go. Acceptable, but consider isolating it behind a build tag or Go extension point if the "minimal binary" goal tightens.
- **CI** (out of scope for v1 per the map): exec plugins that need interactive login will not work headless. CI will need a non-interactive identity, such as a machine-identity kubeconfig.

## Sources

- Kubernetes docs, *Authenticating → client-go credential plugins*: https://kubernetes.io/docs/reference/access-authn-authz/authentication/#client-go-credential-plugins
- client-go `plugin/pkg/client/auth/exec/exec.go`: https://github.com/kubernetes/client-go/blob/master/plugin/pkg/client/auth/exec/exec.go
- client-go `tools/portforward/portforward.go` and `fallback_dialer.go`: https://github.com/kubernetes/client-go/tree/master/tools/portforward
- kubectl `pkg/cmd/portforward/portforward.go`: https://github.com/kubernetes/kubectl/blob/master/pkg/cmd/portforward/portforward.go
- Kubernetes blog, *Kubernetes 1.31: Streaming Transitions from SPDY to WebSockets*: https://kubernetes.io/blog/2024/08/20/websockets-transition/ ; KEP-4006: https://www.kubernetes.dev/resources/keps/4006/
- Kubernetes RBAC bootstrap policy `policy.go`: https://github.com/kubernetes/kubernetes/blob/master/plugin/pkg/auth/authorizer/rbac/bootstrappolicy/policy.go ; RBAC docs: https://kubernetes.io/docs/reference/access-authn-authz/rbac/
- Teleport `tsh` reference: https://goteleport.com/docs/reference/cli/tsh/ (plus local `tsh help kube login|kube credentials|proxy kube`, tsh v18.9.1)
- Teleport PR #4769 (exec-plugin kubeconfig): https://github.com/gravitational/teleport/pull/4769
- Teleport Kubernetes access intro: https://goteleport.com/docs/enroll-resources/kubernetes-access/introduction/
- Teleport Kubernetes access FAQ: https://goteleport.com/docs/enroll-resources/kubernetes-access/faq/
- Teleport per-session MFA: https://goteleport.com/docs/zero-trust-access/authentication/per-session-mfa/
- Teleport Kubernetes troubleshooting (WebSocket GET vs RBAC): https://goteleport.com/docs/enroll-resources/kubernetes-access/troubleshooting/
- Teleport Kubernetes access controls (`kubernetes_resources`): https://goteleport.com/docs/enroll-resources/kubernetes-access/controls/
