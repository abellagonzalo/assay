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
- The kubeconfig is `KUBECONFIG`, then `~/.kube/config`. Credential plugins run before any flow, with no prompt when stdin is not a TTY: log in first.
- Pre-flight opens a tunnel only for the surfaces the selected flows use. It checks that the user may get services, list pods, and get and create `pods/portforward` in the namespace, and reports each failure as a `k8s_*` problem. Tunnels close when the run ends.
- A tunnel that drops, such as when its pod restarts, fails the next call as an `error` of kind `environment` that names the dropped port-forward. It is not reopened.
- There is no in-cluster fallback: a runner inside the cluster binds the service's address directly, without `via`.
- Escape hatch: if the engine cannot open the tunnel, for example because the cluster's login needs a prompt it cannot show, open one yourself with `kubectl port-forward`, and bind the surface to its localhost address without `via`.
