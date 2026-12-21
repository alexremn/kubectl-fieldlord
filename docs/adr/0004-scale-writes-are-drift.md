# ADR-0004: Writes through the scale subresource are drift; ignore rules opt out

- **Status:** Accepted
- **Date:** 2026-12-21

## Context

ADR-0002 left every subresource entry out of the comparison with the main applier.
That is right for `status`, which controllers own. It is wrong for `scale`: a
HorizontalPodAutoscaler and `kubectl scale` use it to write `.spec.replicas`, a
field the main applier can own too. When that write changes the value, the apiserver
takes the field away from the applier, and `drift` reported nothing and exited `0`.

## Decision

- Owners through `scale` are compared like owners of the main resource, in `drift`
  and `drift -f`. `status` stays excluded.
- A `scale` owner never counts as the expected manager, even under the same name.
  `kubectl scale` and `kubectl apply --server-side` both write as `kubectl`, but the
  apiserver tracks them as two managers and the next apply conflicts.
- `--ignore-manager` and `--ignore-path` opt out. Both match exactly, so a mistyped
  rule hides nothing. A field with another unexpected owner is still reported when
  one of its owners is ignored.

## Consequences

- `drift` exits `2` on workloads that are autoscaled on purpose until the caller adds
  an ignore rule. `managedFields` cannot tell that case from a lost field: neither
  shows the applier as an owner.
- `drift -f` with a manifest that leaves out `replicas` stays clean without a rule.
