# assay runs kubeconfig exec credential plugins itself, not through client-go

A `k8s-port-forward` tunnel authenticates as its kubeconfig user. When that user has an `exec` credential plugin (EKS, GKE, OIDC logins and so on), client-go would normally run the plugin itself on the first request. client-go's exec authenticator doesn't watch a context, so a plugin that waits for a browser login couldn't be cut short. It held up pre-flight for the full 30s step timeout, kept running after assay gave up on it, and ran again for every tunnel on the same user.

assay now runs the plugin itself, following the client-go exec credential protocol (`command`/`args`/`env`, `client.authentication.k8s.io/v1` and `v1beta1`, `KUBERNETES_EXEC_INFO` with cluster info when `provideClusterInfo` is set, token or client certificate, `expirationTimestamp`, `installHint`). It runs it in a process group of its own, the same way `${cmd:}` commands are run. The group is killed when the plugin's timeout passes (10s without a TTY, the 30s step timeout with one), when the run is cancelled, or when the run ends. The result is shared by every tunnel on the same kubeconfig user for one run, and a failure is shared too. `rest.Config.ExecProvider` is cleared, so client-go never runs the plugin.

## Considered options

- **Keep client-go's authenticator, with a shorter timeout without a TTY**: a small change, but the plugin would still outlive the run, and each tunnel would still wait out its own timeout.
- **Run the plugin ourselves** (chosen).

## Consequences

- assay owns a copy of the exec credential protocol. A new protocol version, or a new field client-go starts honouring, needs a change here.
- A token goes on each request through a source that runs the plugin again once the token has expired, or after the cluster answers 401. A client certificate is fixed when its tunnel opens: rest.Config has no hook for a certificate that changes. A tunnel already open is not re-authenticated anyway, and a tunnel opened later gets a fresh certificate.
- The legacy `auth-provider` user entries are still left to client-go.
- Credentials are cached in memory for one run only, never across runs.
