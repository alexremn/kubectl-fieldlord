# kubectl-fieldlord

[![release](https://img.shields.io/github/v/release/alexremn/kubectl-fieldlord?sort=semver&color=blue)](https://github.com/alexremn/kubectl-fieldlord/releases)
[![CI](https://github.com/alexremn/kubectl-fieldlord/actions/workflows/ci.yml/badge.svg)](https://github.com/alexremn/kubectl-fieldlord/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/alexremn/kubectl-fieldlord.svg)](https://pkg.go.dev/github.com/alexremn/kubectl-fieldlord)
[![License](https://img.shields.io/github/license/alexremn/kubectl-fieldlord)](LICENSE)

Make Kubernetes Server-Side Apply field ownership legible.

`kubectl fieldlord` parses `managedFields` on any object and tells you who owns each field, whether ownership has drifted from who you expect to be in charge, and — with `predict` — exactly which fields a `--force-conflicts` apply would clobber before you run it. It plugs into your existing `kubectl` workflow.

![kubectl fieldlord explain, drift and predict on a Deployment applied by helm and then changed by hand](docs/demo.gif)

---

## Safety & Privacy

- **`explain` and `drift` are read-only.** They issue only GET requests and never modify your cluster.
- **`predict` is a non-persisting dry-run.** It issues a Server-Side Apply with `DryRun:["All"]` and `Force:false` — no change is persisted. However, the dry-run does invoke server-side mutating and validating admission webhooks. Webhooks that declare `sideEffects: None` or `sideEffects: NoneOnDryRun` are safe. Webhooks lacking that declaration may have real side effects. Run `predict` against a non-production cluster first when your webhook posture is unknown.
- **Talks only to your configured apiserver.** No data leaves your network. No telemetry, no analytics, no phone-home, no LLM.
- **Respects your existing kubeconfig.** All standard kubectl config flags (`--context`, `--kubeconfig`, `-n/--namespace`, etc.) are honored.

---

## Install

### krew (recommended)

```bash
kubectl krew install fieldlord
kubectl fieldlord --version
```

### Homebrew

```bash
brew install alexremn/tap/kubectl-fieldlord
```
Installs the `kubectl-fieldlord` binary on your `PATH`, so `kubectl fieldlord` works immediately.

### From source

Requires Go 1.27 or later (the pinned `k8s.io` v0.38 libraries require it).

```bash
go install github.com/alexremn/kubectl-fieldlord/cmd/kubectl-fieldlord@latest
```

`go install` places the binary as `kubectl-fieldlord` in `$GOPATH/bin` (or `$GOBIN`); put that on your `PATH` and `kubectl` finds it as a plugin.

You can also grab a static binary from the [release assets](https://github.com/alexremn/kubectl-fieldlord/releases) — rename it to `kubectl-fieldlord`, `chmod +x`, and put it on `PATH`.

---

## Usage

### `explain` — per-field ownership table

Show who owns each field of a resource, decoded from `managedFields`.

```
kubectl fieldlord explain <resource>... [-l <selector>] [-A]
```

Aliases: `own`, `who`

**Example:**

```bash
kubectl fieldlord explain deploy/api
```

Default table output:

```
# Deployment/api (server v1.29.2, tier full)
FIELD                                    MANAGER        OPERATION   APIVERSION   SUBRESOURCE   TIME                   MULTI
.metadata.annotations[kubectl.k...]      kubectl        Update      v1                         2024-03-10T08:00:00Z
.spec.replicas                           helm           Apply       apps/v1                    2024-03-10T09:00:00Z
.spec.template.spec.containers[{api}]…  helm           Apply       apps/v1                    2024-03-10T09:00:00Z
.status.availableReplicas                kube-ctrl-mgr  Update      apps/v1      status        2024-03-10T09:01:00Z
```

The `MULTI` column shows `*` when more than one distinct manager claims the same field.

**JSON output:**

```bash
kubectl fieldlord explain deploy/api -o json
```

```json
{
  "schemaVersion": "v1",
  "command": "explain",
  "resource": {
    "group": "apps",
    "version": "v1",
    "kind": "Deployment",
    "namespace": "default",
    "name": "api"
  },
  "serverVersion": "v1.29.2",
  "supportTier": "full",
  "findings": [
    {
      "path": ".spec.replicas",
      "atomic": false,
      "multiOwner": false,
      "owners": [
        {
          "manager": "helm",
          "operation": "Apply",
          "apiVersion": "apps/v1",
          "time": "2024-03-10T09:00:00Z"
        }
      ]
    }
  ],
  "warnings": []
}
```

`atomic` is `true` when the field is a list or map that Server-Side Apply treats as one value (e.g. container `args`), so one manager owns all of it. It comes from the cluster's OpenAPI schema. Without a usable schema, `explain` adds a warning and marks only elements of index-keyed lists. Fields the schema leaves untyped stay `false`.

**Many objects:** `-l/--selector` picks objects by label and `-A/--all-namespaces` looks in every namespace. Both also work with `drift`, and need resource types rather than names:

```bash
kubectl fieldlord explain deploy,sts -l team=payments -A
```

If nothing matches, `drift` with `-l` or `-A` exits `1`, so a mistyped selector cannot pass a CI gate. `explain` prints a warning and exits `0`.

When querying multiple resources, or with `-l` or `-A` whatever the number of matches, with `-o json` or `-o yaml`, the output is a top-level array of envelopes (`[]` when nothing matches). If some of the requested objects cannot be fetched or checked, the others are still shown (as an array) and the command exits `1`; if none could be checked, nothing is printed.

### `drift` — attribute ownership drift

Flag fields owned by a manager other than the expected one.

```
kubectl fieldlord drift <resource>... [-l <selector>] [-A] [--expect-manager <name>] [--ignore-manager <name>]... [--ignore-path <path>]...
```

Without `--expect-manager`, `drift` infers the primary applier: the `Apply`-operation manager that owns the most leaf fields (tie-break: most leaves → most-recent time → alphabetical name). An empty value, for example from an unset variable, is an error. Fields written through the `status` subresource are not compared with the main applier. An object with no `managedFields` is an error (exit `1`), not a clean result.

**Example — inferred primary:**

```bash
kubectl fieldlord drift deploy/api
```

**Example — explicit manager:**

```bash
kubectl fieldlord drift deploy/api --expect-manager helm
```

**Autoscaled workloads:** a HorizontalPodAutoscaler and `kubectl scale` write
`.spec.replicas` through the `scale` subresource. `drift` reports that field with
operation `Update (scale)` and exits `2`, unless the expected manager also owns it.
If the autoscaler is meant to own it, say so with an ignore rule.

**Ignore rules:** both flags also work with `drift -f`, can be repeated, and match exactly.

- `--ignore-manager <name>` leaves out fields owned by that manager. A field that
  another unexpected manager owns too is still reported.
- `--ignore-path <path>` leaves out one field, written as `drift` prints it. Quote
  paths with brackets for the shell: `--ignore-path '.spec.ports[port=80,protocol="TCP"].nodePort'`.

```bash
# The HPA controller runs inside kube-controller-manager.
kubectl fieldlord drift deploy/api --ignore-manager kube-controller-manager
```

**CI gate pattern:**

```bash
kubectl fieldlord drift deploy/api --expect-manager helm -o json
echo "Exit code: $?"
# Exit code 2 if attributed drift is found; 0 if clean; 1 on error.
```

### `drift -f` — manifest-attributed drift (offline)

Compare a desired manifest against the live object and attribute every changed
field to its owner in `managedFields`.

```
kubectl fieldlord drift [<resource>] -f <manifest> [--expect-manager <name>] [--show-values] [--include-status] [--allow-missing] [--ignore-manager <name>]... [--ignore-path <path>]...
```

`-f` accepts a file path or `-` for stdin. The diff is computed entirely offline
after the initial GET — no dry-run is issued.

- **With a resource**, the manifest must hold exactly one object (empty and
  comment-only YAML documents are skipped), and that object must be the resource:
  a different kind, API version, name or namespace is an error.
- **Without a resource**, every object in the manifest is checked, see
  [Whole manifests](#whole-manifests-helm-template).

**Example:**

```bash
kubectl fieldlord drift deploy/api -f desired.yaml --expect-manager helm
```

Default table output:

```
FIELD                                                  EXPECTED   ACTUAL-MANAGER  OPERATION  CHANGE    ATTRIBUTED
.spec.replicas                                         helm       kubectl-edit    Update     modified  true
.spec.template.spec.containers[name="app"].image       helm       helm            Apply      modified  true
.spec.template.spec.containers[name="app"].resources   helm                                  added     false
```

The table's `ATTRIBUTED` column is a bool; the per-field **conflict** flag (which
gates exit 2) is exposed in `-o json` (below). Here `.spec.replicas` is a conflict
(someone ran `kubectl edit`, so it is owned by `kubectl-edit`, not `helm`), the image is a self-change (owned by `helm`),
and `.spec…resources` is an unattributed addition.

**JSON output:**

```bash
kubectl fieldlord drift deploy/api -f desired.yaml --expect-manager helm -o json
```

```json
{
  "schemaVersion": "v1",
  "command": "drift",
  "resource": {
    "group": "apps",
    "version": "v1",
    "kind": "Deployment",
    "namespace": "default",
    "name": "api"
  },
  "findings": [
    {
      "path": ".spec.replicas",
      "expectedManager": "helm",
      "attributed": true,
      "actualOwner": {
        "manager": "kubectl-edit",
        "operation": "Update",
        "apiVersion": "apps/v1"
      },
      "change": "modified",
      "conflict": true
    },
    {
      "path": ".spec.template.spec.containers[name=\"app\"].image",
      "expectedManager": "helm",
      "attributed": true,
      "actualOwner": {
        "manager": "helm",
        "operation": "Apply",
        "apiVersion": "apps/v1"
      },
      "change": "modified"
    },
    {
      "path": ".spec.template.spec.containers[name=\"app\"].resources",
      "expectedManager": "helm",
      "attributed": false,
      "change": "added"
    }
  ],
  "warnings": []
}
```

`change`, `conflict`, and `granularity` are `omitempty` — they are absent in
native drift output and only present in manifest mode.

**`--show-values`** adds what each field is in the manifest and in the cluster: the
columns `DESIRED` and `LIVE` in the table (long values are cut), and the full values
as `desired` and `live` in JSON/YAML. A side that does not have the field shows
`<none>`, or leaves out the key; a field that is there but null shows `null`.

```
FIELD           EXPECTED  ACTUAL-MANAGER  OPERATION  CHANGE    ATTRIBUTED  DESIRED  LIVE
.spec.replicas  helm      kubectl-edit    Update     modified  true        2        5
```

It is off by default because the output often ends up in CI logs:

- For a `Secret`, no value is ever shown, annotations included: the table shows
  `<hidden>` and JSON/YAML has `"valuesHidden": true`.
- Values anywhere else are printed as they are. If passwords or tokens are written
  directly in environment variables, ConfigMaps or custom resources, do not use
  this flag where others can read the log.

**Exit codes for `drift -f`:**

| Code | Meaning |
|------|---------|
| `0`  | No conflicts. Self-changes, additions, and degraded findings do not gate exit 2. |
| `1`  | An empty `--expect-manager`, a decode error, an object that is not in the cluster, a manifest that does not match the named resource, a changed field whose owner cannot be known (below), or other runtime error. |
| `2`  | At least one **conflict** (a Modified or Removed field owned by a manager other than `--expect-manager`). Only emitted when `--expect-manager` is named. |

**Without `--expect-manager`, `drift -f` is informational.** With no named baseline,
every finding is classified as self-change, addition, or degraded — exit `2` is never
produced. Manifest mode does not infer a primary applier. An empty value, for example
from an unset variable, is an error (exit `1`), so it cannot turn a check off.

**Removed fields need `--expect-manager`.** A field missing from the manifest
cannot be told apart from one the apiserver defaulted, so a removal is reported
only when `--expect-manager` owns that field. Without `--expect-manager`, or when
that manager owns no fields on the object, `drift -f` warns that removals were
not checked.

**Exit `0` does not mean that the manifest and the cluster are the same.** A field
that someone deleted from the live object has no owner left, so it shows as `added`,
like a field that is new in the manifest, and does not gate.

**A changed field that is owned only through a subresource such as `status`** is not
counted as a conflict. `drift -f` warns with the field and its manager.

**A changed field whose owner cannot be known** exits `1` when `--expect-manager` is
given; the finding is still shown. This happens when the object has no readable
`managedFields`, or when a manager wrote it in another API version, where fields can
have other names (an `autoscaling/v1` manifest and a change made through
`autoscaling/v2`). Compare with a manifest in that version, or accept the field with
`--ignore-path`.

**Secrets with `stringData`** are compared as `data`, the way the apiserver stores
them. When one manager writes a key as `data` and another as `stringData`, the
apiserver keeps both as owners and does not record who wrote last. `drift -f` then
reports the other manager, so a later change of your own to that key is a conflict too.

**`--include-status`** opts the `status` subresource into the diff. By default
status fields are excluded from both sides before diffing.

**Schema degradation (CRDs without a schema):** when the live cluster has no
OpenAPI v3 schema for the resource type (any other failure to read the schema is an
error), the diff falls back to a deduced
converter that treats lists as atomic. Affected paths are reported at
containing-list granularity and labeled `granularity: "list"` in JSON output,
with a warning. The paths are never wrong-keyed — they are coarser than ideal.

**Canonicalization residual:** a value the author writes that the apiserver
normalizes on admission (e.g. resource quantity `1000m` → `1`, `1024Mi` → `1Gi`) will appear as
a Modified field and may be flagged as a conflict even though the author's intent
is satisfied. This is a structural limitation of offline diffing. `predict` (which
issues an actual SSA dry-run) does not have this issue.

**Pointer to `predict`:** for the server-authoritative clobber set (exactly which
fields a `--force-conflicts` apply would overwrite), use `predict`. With `--show-fix` it
also prints the commands to take them. `drift -f`
and `predict` answer different questions and can legitimately return different
results on the same resource — this is expected, not a bug. See
[Three-way exit semantics](#three-way-exit-semantics).

#### Whole manifests (`helm template`)

Leave out the resource and `drift -f` and `predict` check every object in the
manifest, `List` items included:

```bash
helm template api ./chart -n prod --no-hooks | kubectl fieldlord drift -f - -n prod --expect-manager helm
helm template api ./chart -n prod --no-hooks | kubectl fieldlord predict -f - -n prod --as-manager helm
```

- Objects without a namespace are looked up in `-n`, or the kubeconfig default.
- An object that is not in the cluster cannot be compared: the others are still
  shown and the command exits `1`. `--no-hooks` leaves out Helm hooks, which
  usually no longer exist.
- `--allow-missing` is for charts that add objects: each missing one becomes a
  warning on stderr, and the others set the exit code. If no object in the
  manifest exists, the command still exits `1`, because that usually means the
  wrong namespace or cluster. One object that exists is enough, and a
  cluster-wide one such as a ClusterRole counts, so with this flag read the
  warnings: a wrong `-n` can pass.
- `-o json|yaml` is always an array, one envelope per object that was checked.
- One run exits `1` if any object could not be checked, else `2` if any has a
  conflict, else `0`.

---

### Three-way exit semantics

Native `drift`, `drift -f`, and `predict` answer three distinct questions. They
can legitimately differ on exit code for the same resource:

| Tool | Question answered | Conflict definition | Schema needed |
|------|------------------|---------------------|---------------|
| `drift` (native) | Which live fields are owned by a manager I didn't expect? | Any field owned by a non-expected manager | No |
| `drift -f` | Which desired-vs-live changes are owned by someone else? | Desired field Modified/Removed by a non-expected manager | Yes (degrades without) |
| `predict` | Which fields would `--force-conflicts` overwrite? | apiserver-reported SSA conflict set | Yes (server-side) |

A resource may show exit `2` from `predict` (a field your manager would
force-take from another) while `drift -f` shows exit `0` (the desired and live
values already match for that field, so no diff to attribute). Conversely,
`drift -f` may show a conflict for a field the apiserver would not report in a
dry-run, due to the canonicalization residual. Treat each tool's output as the
answer to its own specific question.

---

### `predict` — clobber predictor (SSA dry-run)

Show which fields a `--force-conflicts` apply would clobber and who currently owns them.

```
kubectl fieldlord predict [<resource>] -f <manifest> --as-manager <name> [--show-fix] [--allow-missing]
```

Both `-f` (file path or `-` for stdin) and `--as-manager` are required. With a resource, the manifest must hold exactly one object describing it; without one, every object in the manifest is checked (the same rules as `drift -f`, see [Whole manifests](#whole-manifests-helm-template)).

`predict` issues a Server-Side Apply dry-run (`DryRun:["All"]`, `Force:false`) against the live object. The conflict set returned — the fields a `--force-conflicts` would overwrite — is the output. No change is persisted. See the [Safety & Privacy](#safety--privacy) section for webhook considerations.

`predict` requires Kubernetes >= 1.22 (Server-Side Apply GA). It fast-fails with an error on older servers.

**`--show-fix`** prints the commands that would take the reported fields, a preview and
the forced apply. fieldlord never runs them:

```
To take these fields for "helm" and overwrite their values, apply the manifest. This changes everything in it, not only these fields.
Preview:
  kubectl diff --server-side --force-conflicts --field-manager=helm --namespace=prod -f api.yaml
Apply:
  kubectl apply --server-side --force-conflicts --field-manager=helm --namespace=prod -f api.yaml
To leave these fields to their current owners, remove them from the manifest.
```

- They go to stderr, so JSON and YAML output stays valid, and they repeat your
  connection flags such as `--context`. A `--token`, or a URL with a login in it, is
  replaced with a placeholder. The quoting is for POSIX shells, not PowerShell.
- There is no command when an object was not checked, including new ones that
  `--allow-missing` let through, or when the manifest has objects outside the
  namespace given with `-n`.
- If Helm, Argo CD, Flux or another tool deploys the manifest, use that tool's own way
  to force the change, or it may not know about it.
- `kubectl diff` prints field values, though not those of Secrets.

**Example:**

```bash
kubectl fieldlord predict deploy/api -f desired.yaml --as-manager argocd-controller
```

Default table output:

```
FIELD                             CLOBBERS-MANAGER       OPERATION
.spec.replicas                    helm-controller        Apply
.spec.template.spec.containers    another-manager        Apply
```

**JSON output:**

```bash
kubectl fieldlord predict deploy/api -f desired.yaml --as-manager argocd-controller -o json
```

```json
{
  "schemaVersion": "v1",
  "command": "predict",
  "resource": {
    "group": "apps",
    "version": "v1",
    "kind": "Deployment",
    "namespace": "default",
    "name": "api"
  },
  "findings": [
    {
      "path": ".spec.replicas",
      "lowConfidence": false,
      "currentOwner": {
        "manager": "helm-controller",
        "operation": "Apply",
        "apiVersion": "apps/v1"
      }
    }
  ],
  "warnings": []
}
```

`lowConfidence: true` is set on servers affected by kubernetes/kubernetes#119141
(~1.27 range) where the conflict set may be incomplete.

**Warnings:**

- If `--as-manager` owns no Apply-operation fields on the live object, `predict`
  prints a warning (the result may still be useful).
- The apiserver reports no conflict between a Secret key written as `stringData` and
  the same key written as `data`, so an apply can overwrite more than `predict` lists.
  `predict` warns when a Secret has such keys; check it with `drift -f`.
- Warnings go to stderr and are also listed in the `warnings` array of
  `-o json|yaml` output.

**Exit codes for `predict`:**

| Code | Meaning |
|------|---------|
| `0`  | No conflicts — the apply would succeed without `--force-conflicts`. |
| `1`  | Runtime error; OR the server returned a non-409 response (e.g. webhook dry-run failure, "could not predict"); OR Kubernetes < 1.22. |
| `2`  | Non-empty clobber set — at least one field would be force-taken. Use this as your CI gate. |

---

## Exit codes

| Code | Command | Meaning |
|------|---------|---------|
| `0`  | all | Success. No attributed drift (`drift`/`drift -f`), no clobber conflicts (`predict`), or field ownership table (`explain`, always 0). |
| `1`  | all | Runtime error: authentication failure, resource not found, decode error, cardinality error, unsupported server version, or "could not predict" (non-409 dry-run failure). |
| `2`  | `drift`, `drift -f`, `predict` | Diagnostic signal: attributed drift found (`drift` native), conflict owned by another manager when `--expect-manager` is named (`drift -f`), or non-empty clobber set (`predict`). Use as CI gate. |

`drift -f` without a named `--expect-manager` never produces exit `2` — the mode
is informational. See [Three-way exit semantics](#three-way-exit-semantics) for
when the three tools can legitimately disagree on the same resource.

---

## Global flags

| Flag | Default | Description |
|------|---------|-------------|
| `-o`, `--output` | `table` | Output format: `table`, `json`, or `yaml`. |
| `--no-color` | `false` | Disable colored table output. Also honors the `NO_COLOR` environment variable. |
| `--skip-version-check` | `false` | Skip the server-version capability probe at startup. |
| `-n`, `--namespace` | (from kubeconfig) | Kubernetes namespace. |
| `--context` | (from kubeconfig) | Kubeconfig context to use. |
| `--kubeconfig` | `~/.kube/config` | Path to kubeconfig file. |

All standard `kubectl` config flags from `k8s.io/cli-runtime` are supported.

---

## Kubernetes compatibility

| Kubernetes version | Support tier | Notes |
|-------------------|-------------|-------|
| >= 1.22 | **Full** | SSA is GA; all features work as documented. |
| 1.18 – 1.21 | **Best-effort** | `explain` and `drift` work; SSA was beta in this range. |
| < 1.18 | **Unsupported** | A warning is printed at startup. |

A capability probe runs at startup and prints a tier warning when the server is below full support. Suppress it with `--skip-version-check`.

---

## Shell completion

```bash
kubectl fieldlord completion bash   >> ~/.bash_completion
kubectl fieldlord completion zsh    >> ~/.zshrc
kubectl fieldlord completion fish   > ~/.config/fish/completions/kubectl_fieldlord.fish
kubectl fieldlord completion powershell
```

These complete the `kubectl-fieldlord` command. For `kubectl fieldlord <TAB>`, kubectl's
own completion looks for a helper on your `PATH`; save this as an executable file named
`kubectl_complete-fieldlord`:

```sh
#!/bin/sh
exec kubectl-fieldlord __complete "$@"
```

---

## Prior art & acknowledgements

kubectl-fieldlord would not exist without the pioneering work of:

- [ahmetb/kubectl-fields](https://github.com/ahmetb/kubectl-fields) — field path exploration for Kubernetes objects.
- [tt-kuma/kubectl-colorize-managed-fields](https://github.com/tt-kuma/kubectl-colorize-managed-fields) — colorized rendering of `managedFields`.

---

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
