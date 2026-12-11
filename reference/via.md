### Reaching it through a port-forward

A binding can reach an in-cluster service through a Kubernetes port-forward that the engine opens. Set `via`, and write `{endpoint}` where the tunnel's local address (`127.0.0.1:<port>`) goes in the {{ENDPOINT_KEYS}}:

```yaml
environments:
  staging:
    {{EXAMPLE}}
      via: { k8s-port-forward: { context: staging, namespace: shop, target: svc/orders, port: {{EXAMPLE_PORT}} } }
```

- `target` is `svc/<name>` or `pod/<name>`; `port` is the service's port, or the pod's. A service is resolved to one of its Ready pods, and its port to that pod's target port, as `kubectl port-forward` does. `context` is optional and picks the kubeconfig context; `namespace`, `target` and `port` are required, and all are literal values.
- `{endpoint}` is required when `via` is set, and allowed only then (`endpoint_placeholder`).
- The kubeconfig is `KUBECONFIG`, then `~/.kube/config`. A user's `exec` credential plugin runs before any flow. The engine runs it itself, as client-go would, but in a process group of its own that is killed when it times out or the run ends:
  - Without a TTY, it gets no stdin and 10s to answer, and `interactiveMode: Always` fails at once. A plugin that waits for a login fails as `k8s_credentials`: run `kubectl` with the same context in a terminal to log in, then run assay again.
  - With a TTY, it gets 30s, so you can log in, and the terminal, unless its `interactiveMode` is `Never`.
  - Its process group, and anything the plugin left running in it, is killed when the run ends.
  - Its answer is shared by every tunnel on the same kubeconfig user for the whole run, and so is a failure: the plugin runs once. A token runs it again once it has expired or the cluster rejects it. A client certificate holds for the tunnel it opened.
  - A plugin that is not found fails with its `installHint`, and one that exits non-zero with the last line of its stderr.
- Pre-flight opens a tunnel only for the surfaces the selected flows use. It checks that the user may get services, list pods, and get and create `pods/portforward` in the namespace, and reports each failure as a `k8s_*` problem. Tunnels close when the run ends.
- A tunnel that drops, such as when its pod restarts, fails the next call as an `error` of kind `environment` that names the dropped port-forward. It is not reopened.
- There is no in-cluster fallback: a runner inside the cluster binds the service's address directly, without `via`.
- Escape hatch: if the engine cannot open the tunnel, for example because the cluster's login needs a prompt it cannot show, open one yourself with `kubectl port-forward`, and bind the surface to its localhost address without `via`.

### Reaching it through Teleport

A binding can reach a database behind Teleport through a tunnel that the engine opens with `tsh proxy db --tunnel`. Set `via`, and write `{endpoint}` where the tunnel's local address (`127.0.0.1:<port>`) goes in the {{ENDPOINT_KEYS}}:

```yaml
environments:
  staging:
    {{EXAMPLE}}
      via: { teleport-db: { service: orders-db, db_user: qa, db_name: orders, proxy: teleport.example.com:443, cluster: staging } }
```

- `service` is the database's name in `tsh db ls`, and `db_user` the database user to connect as; both are required. `db_name`, `proxy` and `cluster` are optional. All are literal values.
- `{endpoint}` is required when `via` is set, and allowed only then (`endpoint_placeholder`). It is the only placeholder: a user written in the binding, such as a DSN's, is yours to keep in step with `db_user`.
- The engine drives `tsh`, never the Teleport API, and runs it without stdin, so it never prompts: log in first. `proxy` is passed as `--proxy=<proxy>` to every `tsh` call, and `cluster` as `--cluster=<cluster>` to `tsh db ls` and `tsh proxy db`.
- Pre-flight opens a tunnel only for the surfaces the selected flows use, after these checks, each with its problem code:
  - `teleport_tsh`: `tsh` is not on `PATH`.
  - `teleport_session`: `tsh status` fails, or the session has expired. Run `tsh login` first.
  - `teleport_database`: `tsh db ls` does not list `service`, or the database does not allow `db_user` (`*` allows any user).
  - `teleport_tunnel`: `tsh proxy db` exits, or does not accept connections within 15s. The message quotes the end of its stderr.
- `tsh proxy db` runs in a process group of its own, which is stopped when the run ends, however it ends: SIGTERM, then SIGKILL 2s later. A second SIGINT kills it at once.
- A tunnel that drops, such as when `tsh` exits, fails the next call as an `error` of kind `environment` that names the dropped Teleport tunnel and quotes the end of `tsh`'s stderr. It is not reopened.
- Known limit: if the Teleport session expires mid-run, `tsh` may try to log in again. It cannot prompt, so the tunnel will likely drop.
- Escape hatch: if the engine cannot open the tunnel, open one yourself with `tsh proxy db --tunnel`, and bind the surface to its localhost address without `via`.
