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
