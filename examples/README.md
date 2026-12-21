# Examples

> **Warning:** Run these examples only on a **disposable** cluster (kind or k3d).
> Never apply them to a shared or production cluster.

## hpa-replicas-fight: seeing the ownership conflict

This example demonstrates the classic field-ownership fight where an HPA controller
continuously overwrites `spec.replicas` on a Deployment, conflicting with any other
field manager (Helm, kubectl apply, Argo CD, etc.) that also sets that field.

### Prerequisites

- A throwaway cluster: `kind create cluster` or `k3d cluster create demo`
- `kubectl-fieldlord` installed (see the root README)
- Note the kubectl and Kubernetes server versions you are using:
  ```
  kubectl version
  ```

### Steps

**1. Apply the manifest with a known field manager**

```bash
kubectl apply --server-side \
  --field-manager=demo \
  -f examples/hpa-replicas-fight.yaml
```

**2. Wait for the HPA to run its first reconcile**

```bash
kubectl get hpa replicas-fight --watch
```

The manifest sets `replicas: 2` and `minReplicas: 3`, so the HPA raises the
Deployment to 3 replicas on its first reconcile, even on a cluster without
metrics-server. Once `REPLICAS` shows 3, the HPA controller has written
`spec.replicas` through the Deployment's `scale` subresource.

**3. Inspect field ownership with kubectl-fieldlord**

Show every field and its owner:

```bash
kubectl fieldlord explain deploy/replicas-fight
```

Ask what `demo`'s next apply would take back from the HPA. `predict` takes a
manifest with exactly one object, so save the Deployment document from
`examples/hpa-replicas-fight.yaml` (without the HPA) as `deployment.yaml`, then
run:

```bash
kubectl fieldlord predict deploy/replicas-fight -f deployment.yaml --as-manager demo
```

If `.spec.replicas` is listed (exit code 2), you have reproduced the fight.

### What to look for

- `kubectl fieldlord explain` shows `.spec.replicas` owned by
  `kube-controller-manager` (operation `Update`, subresource `scale`): the HPA
  controller runs inside kube-controller-manager and scales through the `scale`
  subresource.
- `kubectl fieldlord predict` lists `.spec.replicas` with that owner: `demo`'s
  next apply would conflict on it.
- `kubectl fieldlord drift deploy/replicas-fight --expect-manager demo` flags
  `.spec.replicas` with operation `Update (scale)` and exits `2`. If the HPA is
  meant to own replicas, add `--ignore-manager kube-controller-manager`, and drop
  `replicas` from the Deployment manifest to end the fight.

### Cleanup

```bash
kind delete cluster   # or: k3d cluster delete demo
```
