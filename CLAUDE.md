# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

A kubectl plugin (`kubectl fieldlord`) that reads `managedFields` and reports who owns each field (`explain`), where ownership has drifted (`drift`, `drift -f`), and what a `--force-conflicts` apply would overwrite (`predict`).

## Commands

The `make` targets call the host toolchain:

```bash
make build    # bin/kubectl-fieldlord, with version ldflags
make test     # go test -race ./...   (unit only)
make cover    # CI fails below 80% total
make lint     # golangci-lint run; CI pins v2.16.0 and adds --build-tags integration

go test -race ./pkg/drift -run TestName              # single test
go test ./pkg/ownership -run Golden -update          # regenerate golden files
```

`make test` and plain `make lint` never compile `test/integration/` (build tag `integration`), so a break there only shows up in CI or with the commands below.

In Docker, matching CI:

```bash
# lint, integration files included
docker run --rm -v "$PWD":/src -w /src \
  -v kubectl-fieldlord-gomod:/go/pkg/mod -v kubectl-fieldlord-gocache:/root/.cache \
  golangci/golangci-lint:v2.16.0 golangci-lint run --build-tags integration

# unit tests; append e.g. `./pkg/drift -run TestName` in place of ./...
docker run --rm -v "$PWD":/src -w /src \
  -v kubectl-fieldlord-gomod:/go/pkg/mod -v kubectl-fieldlord-gocache:/root/.cache \
  golang:1.27 go test -race ./...

# integration tests on a real kube-apiserver + etcd; CI runs K8S=1.34.1 and K8S=1.37.0
docker run --rm -v "$PWD":/src -w /src -e K8S=1.37.0 \
  -v kubectl-fieldlord-gomod:/go/pkg/mod -v kubectl-fieldlord-gocache:/root/.cache \
  -v kubectl-fieldlord-envtest:/root/.local/share/kubebuilder-envtest \
  golang:1.27 sh -c '
    go install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(go list -m -f "{{.Version}}" sigs.k8s.io/controller-runtime) &&
    KUBEBUILDER_ASSETS=$(setup-envtest use $K8S -p path) go test -race -count=1 -tags integration ./test/integration/'
```

Add `-run TestCLI/explain_json` to the last line for one integration test. Run this lane for changes to `pkg/kube`, `pkg/ownership`, `pkg/drift`, `pkg/predict`, `pkg/cmd`, or the k8s/structured-merge-diff dependencies.

## Architecture

`docs/architecture.md` has the package map and `docs/adr/` the reasoning. Dependencies point downward only: `pkg/cmd` orchestrates `pkg/kube` (client glue), `pkg/ownership` (decoding), `pkg/drift`, `pkg/predict` and `pkg/render`. `render` must not import `drift` or `predict`, which is why `DriftRow` and `PredictRow` duplicate fields.

**Paths are join keys.** Every path string comes from structured-merge-diff's `fieldpath.Path.String()`: the ownership decoder, the `drift -f` diff and the apiserver's conflict causes all use it. Attribution is plain string equality against `ownership.Model`, so never build or reformat a path by hand. This is also why decoding goes through structured-merge-diff and not a custom parser (ADR-0001).

**Three commands, three different questions.** They may legitimately disagree on the same object:
- `drift` (native): `managedFields` only. With no `--expect-manager` it infers the primary applier, and errors if there is no Apply manager rather than guessing (ADR-0002).
- `drift -f`: local `live.Compare(desired)` using the cluster's OpenAPI v3 schema. Only the *Removed* set is intersected with the fields the expected manager owns, to hide apiserver defaults; doing the same to *Modified* would hide real conflicts. Without a schema it falls back to list granularity, labelled as such. It never infers a manager (ADR-0003).
  A Secret's `stringData` is folded into `data` first, and so is its ownership (`drift.FoldStringData`, `drift.Ownership`).
- `predict`: a server-side apply with `DryRun: All` and `Force: false`, reading the conflicts out of the 409.

Fields owned only through the `status` subresource are never compared with the main applier. `scale` writers are compared, and never count as the expected manager even under the same name (ADR-0004).

**No false all-clear.** When a result is uncertain, return an error or a warning, not an empty finding set. For example, `predict` treats a 409 without field-manager causes as an error, because the apply would fail.

**Exit codes are a public contract**, used as CI gates: `0` clean, `1` error, `2` findings. Commands return `&ExitError{Code: 2}` with a nil `Err` for findings, and `main.run` maps it. `drift -f` returns 2 only for conflicts, and only with `--expect-manager`; with it, a changed field whose owner cannot be known (`ownershipGap`) is an error, 1. With several objects, 1 outranks 2 and the objects that could be checked are still shown (`finish` in `pkg/cmd/options.go`).

**The JSON/YAML envelope is also public** (`schemaVersion: v1`, `pkg/render/envelope.go`). `warnings` must be `[]`, never null. New per-finding fields should be `omitempty`.

**Read-only promise.** `explain` and `drift` only issue GETs; `predict` must keep both dry-run and non-force. The README's Safety section guarantees this; `TestProbe_SendsNonForcedDryRunApply` checks the `predict` half.

**Secret values never reach the output.** `drift -f --show-values` is opt-in and hides every value of a `Secret`, annotations included. Schema errors quote the offending value, so errors about one object go through `drift.HideSecretValue`. Parser errors can quote a whole object that has no `kind`, so they go through `kube.DecodeError`.

## Testing

`cmdOptions` in `pkg/cmd/options.go` has injectable functions (`resolve`, `resolveManifest`, `predict`, `diff`, `typeConverter`). Unit tests replace them and set `skipVersionCheck`, so `runExplain`, `runDrift`, `runDriftManifest` and `runPredict` need no cluster. The real client glue is covered only by the integration tests, where `TestCLI` runs the whole command tree against envtest.

## Conventions

- Sign off every commit (`git commit -s`, DCO) and use Conventional Commits with a subject under 72 characters.
- `//nolint` needs a specific linter and an explanation, and unused ones fail lint.
- Keep the `k8s.io/*` modules on the same version. The `structured-merge-diff` major version must match the one apimachinery uses.

## Release

Pushing a `v*` tag runs `release.yml`: full CI, then GoReleaser, which creates a **draft** GitHub release and updates the Homebrew tap. Publishing the draft by hand triggers `krew.yml`, which opens the krew-index PR. Archive names carry no version because `.krew.yaml` depends on them.
