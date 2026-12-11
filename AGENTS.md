# AGENTS.md

Guidance for agents and contributors working in this repository. [CONTRIBUTING.md](CONTRIBUTING.md) is the full reference; this file is the short version.

## Purpose

hive-operator is a Go Kubernetes operator for the tuna-os Hive fleet. It models rotation, healing, credential sharing and pacing (formerly shell CronJobs) as CRDs and controllers, with Prometheus metrics and a fleet dashboard. See [README.md](README.md) for controller status and [DESIGN.md](DESIGN.md) before changing reconciliation or shadow-diff behaviour.

## Layout

- `api/v1alpha1/` - CRD types and generated deepcopy code.
- `internal/controller/` - reconcilers. Other `internal/*` packages hold policy and clients (`rotation`, `liveness`, `usage`, `sharedauth`, `housekeeping`, `hiveclient`, `dashboard`, `metrics`, `registry`, `imageresolve`).
- `cmd/` - `main.go` (manager), `hive-shadow-diff`, `hive-usage`.
- `config/` - `crd/`, `rbac/`, `manager/` manifests (generated or deployment), `samples/`, `usage/`.
- `docs/` - promotion and operational runbooks.
- `changelog.d/` - changelog fragments; format in `changelog.d/README.md`.

## Build and test

Targets in `Makefile`: `make generate`, `make manifests`, `make fmt`, `make vet`, `make test` (`go test ./... -count=1`), `make build`, `make all`. On every pull request, `ci` (`.github/workflows/ci.yml`) runs `go build ./...`, `go vet ./...` and `go test ./... -count=1`, and `govulncheck` and `actions-security` also gate the PR. [CONTRIBUTING.md](CONTRIBUTING.md#pull-request-checks) says what each one checks and how to run it locally. CI is the verdict.

Do not hand-edit generated files. After API or RBAC changes, regenerate with `make generate` and `make manifests` and commit the diff with the source change.

## Conventions

- Every controller moves `Observe` -> `Shadow` -> `Enforce`, per object. Do not promote to `Enforce`, or retire a CronJob, without reading the matching `docs/` runbook. Suspend the corresponding CronJob in the same change as the promotion.
- Add or update tests for controller transitions and parity rules. Keep golden fixtures that document live shell output.
- User-visible changes need a changelog fragment under `changelog.d/`. Documentation-only changes do not.
- Never commit credentials, kubeconfigs, API keys or copied production state. Do not point sample or promotion commands at a production cluster.
- Changes to promotion order, controller authority, image rollout, credentials or production manifests need explicit maintainer review.

## Commits and PRs

- Sign off every commit (DCO): `git commit -s`.
- Open PRs against `main` with a summary, verification notes, cluster-impact notes and any rollout or rollback steps.

## Working alongside Hive

This repository is worked by Hive, an automated agent fleet that claims
issues labelled `stage/010-actionable` + `approved-direction`. If you are
an agent that is not Hive, feed and unblock that pipeline rather than
running a parallel one. Canonical guidance:
<https://github.com/tuna-os/.github/blob/main/AGENTS.md#working-alongside-hive>

- Don't implement or open a PR covering a `stage/010-actionable` +
  `approved-direction` issue unless James explicitly directs you to;
  skip anything with a live `hive:claim`, `stage/020-claimed`, or
  `stage/030-pr-in-progress`.
- Shape Hive-ready issues (problem, evidence, scope, acceptance
  checklist) instead of writing parallel PRs, and never add
  `approved-direction` to your own filings — that is a human signal.
- An open PR covering an issue locks Hive out of it
  (`stage/040-covered-by-pr`), even if red or abandoned: land promptly
  or close it and release the issue. Resolve review threads promptly.
- Be CI-light: never re-run a full suite to check greenness (cancelled
  ≠ failed), don't push no-op branch updates, batch related changes.
- Label honestly (`epic` is never-claim; `stage/045-needs-decision`
  parks for a maintainer ruling) and don't strip Hive's `stage/*`,
  `agent/*`, or `hive/*` labels.
- Security-sensitive work (auth, crypto, canonicalisation,
  account-recovery, sec-check findings) stays human-gated: shape the
  issue, flag the risk, and stop.
