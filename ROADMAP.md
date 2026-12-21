# Roadmap

## Shipped in v0.1.x

- `explain`: per-field ownership decoded from `managedFields`, keyed on
  `(manager, operation, apiVersion, subresource)`.
- `drift`: ownership drift attributed to a field manager, with an inferred
  primary applier or `--expect-manager`.
- `drift -f`: desired-vs-live diff against the cluster's OpenAPI v3 schema, each
  changed field attributed to its owner. Falls back to list granularity, with a
  warning, when there is no schema. Values the apiserver normalizes on admission
  (e.g. quantity `"1"` → `"1Gi"`) can show as spurious conflicts; see
  [ADR-0003](docs/adr/0003-local-diff-is-schema-dependent.md).
- `predict`: a Server-Side Apply with `DryRun: All` and `Force: false` that
  reports which fields a `--force-conflicts` apply would overwrite, and who owns
  them. Needs Kubernetes >= 1.22; `lowConfidence` on ~1.27 servers
  (kubernetes/kubernetes#119141).
- `table` / `json` / `yaml` output with a versioned envelope; exit codes for CI
  gates; a server-version probe that warns and never blocks.
- Releases for linux/darwin/windows × amd64/arm64 through GoReleaser, with
  cosign signatures, SPDX and CycloneDX SBOMs and SLSA provenance. Installed
  through krew (publishing a release opens the krew-index PR) and Homebrew.

## v0.2.0: fixes with behavior changes

Pre-1.0, a change to exit codes or JSON output bumps the minor version. Scripts
may need updating for:

- `drift` on several objects prints one JSON array, not one document per object.
- `drift -f` and `predict` exit `1` for a manifest with several objects or for
  another object (`drift -f` used to exit `0`).
- `drift` exits `1` on an object without `managedFields` (it used to exit `0`).
- `findings` is `[]`, never `null`.

Fixes:

- Several objects give one JSON/YAML array (`[]` when nothing matches); every
  object is checked even when one fails, and found objects are shown when
  others are missing. `findings` is `[]`, never `null`.
- `drift -f` and `predict` reject a manifest with several objects or for another
  object, and skip empty YAML documents.
- No false all-clear: `drift` on an object without `managedFields` is an error;
  `drift -f` warns when removed fields could not be checked; the `drift` table
  shows decode warnings; `predict` lists its warnings in JSON.
- `drift -f` no longer reports `.metadata.annotations` as removed on objects
  applied with client-side `kubectl apply`; the best-effort tier (1.18–1.21)
  now warns as documented.

## v0.3.0: scale writes, ignore rules

Scripts may need updating for:

- `drift` and `drift -f` report `.spec.replicas` changed through the `scale`
  subresource (HorizontalPodAutoscaler, `kubectl scale`) and exit `2`. See
  [ADR-0004](docs/adr/0004-scale-writes-are-drift.md).
- `atomic` in `explain` JSON/YAML follows the OpenAPI schema, so fields such as
  `.args` are now `true`.
- Building from source needs Go 1.27.

New:

- `--ignore-manager` and `--ignore-path` for `drift` and `drift -f`.
- Kubernetes 0.38 libraries (structured-merge-diff v7).

## v0.4.0: many objects at once

- Many objects at once: `-l` and `-A` for `explain` and `drift`; `drift -f` and
  `predict` without a resource check every object in the manifest (`helm template`
  output), and `--allow-missing` accepts objects that do not exist yet.
- `drift` with `-l` or `-A` exits `1` when nothing matches.

## v0.4.1

- `drift -f` and `predict` no longer print Secret values in error messages about a
  broken manifest (a wrongly typed field, a missing `kind`, a YAML error). These
  errors now give the position, not the parser's text.

## v0.5.0: values and fix commands

- `drift -f --show-values` shows the desired and live value of each field. Secrets
  stay hidden.
- `predict --show-fix` prints the commands that would take the reported fields, and
  never runs them. `drift -f` has no such flag: a forced apply can overwrite fields
  that it does not report.
- Field names with control characters are escaped in tables and warnings. A custom
  resource could use them to hide a row.
- `predict` reports the right owner entry when one manager owns a field both directly
  and through a subresource.

## v0.6.0

- Offline input (objects from files, no cluster).

## Backlog

- Bounded work for very large objects (many `managedFields` entries or large
  `FieldsV1` blobs).
- Surfacing a mismatch between an entry's `apiVersion` and the served version.
