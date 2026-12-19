# k8s_gateway

A CoreDNS plugin that serves DNS records for external endpoints exposed by a
Kubernetes cluster: external DNS for CoreDNS.

It reads Ingress hosts and Gateway listener hostnames, and returns A, AAAA, or
CNAME records using their load-balancer addresses.

## Configuration

```corefile
example.org {
    k8s_gateway example.org
}
```

The plugin accepts one or more zones and these optional settings:

```corefile
k8s_gateway example.org {
    ttl 60
    resources Ingress Gateway
    kubeconfig /path/to/kubeconfig
    mname ns.example.org.
    rname hostmaster.example.org.
}
```

| Setting | Description |
| --- | --- |
| `ttl` | Record TTL in seconds. Default: `60`. |
| `resources` | Watch `Ingress`, `Gateway`, or both. Default: both. |
| `kubeconfig` | Kubernetes credentials file. Omit to use standard kubeconfig loading or in-cluster credentials. |
| `mname`, `rname` | Set both to reply authoritatively. |

> [!NOTE]  
> Use `resources Ingress` if Gateway API is not installed.

## Kubernetes access

The following access is needed.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: k8s-gateway
rules:
  - apiGroups: [networking.k8s.io]
    resources: [ingresses]
    verbs: [get, list, watch]
  - apiGroups: [gateway.networking.k8s.io]
    resources: [gateways]
    verbs: [get, list, watch]
```
